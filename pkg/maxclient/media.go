// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package maxclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"
	"time"
)

type uploadInfo struct {
	URL     string `json:"url"`
	FileID  Int    `json:"fileId"`
	VideoID Int    `json:"videoId"`
	Token   string `json:"token"`
}

// ErrMediaTooLarge is returned when media is larger than the caller wants it.
var ErrMediaTooLarge = errors.New("media is too large")

// do sends a request to a media or upload link. Those carry their access rights in the query, so
// it's left out of the errors, which end up in logs and rooms.
func (c *Client) do(req *http.Request) (*http.Response, error) {
	resp, err := c.media.Do(req)
	return resp, withoutQueries(err)
}

// Download fetches a media URL (photo base URL, file URL, sticker URL, ...).
func (c *Client) Download(ctx context.Context, mediaURL string, maxSize int64) ([]byte, string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, mediaURL, nil)
	if err != nil {
		return nil, "", withoutQueries(err)
	}
	req.Header.Set("User-Agent", c.cfg.UserAgent.HeaderUserAgent)
	req.Header.Set("Origin", c.cfg.Origin)
	req.Header.Set("Referer", c.cfg.Origin+"/")
	resp, err := c.do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("unexpected status %d downloading media", resp.StatusCode)
	}
	if maxSize > 0 && resp.ContentLength > maxSize {
		return nil, "", fmt.Errorf("%w (%d > %d bytes)", ErrMediaTooLarge, resp.ContentLength, maxSize)
	}
	var reader io.Reader = resp.Body
	if maxSize > 0 {
		reader = io.LimitReader(resp.Body, maxSize+1)
	}
	data, err := io.ReadAll(reader)
	if err != nil {
		return nil, "", err
	}
	if maxSize > 0 && int64(len(data)) > maxSize {
		return nil, "", fmt.Errorf("%w (> %d bytes)", ErrMediaTooLarge, maxSize)
	}
	return data, resp.Header.Get("Content-Type"), nil
}

// UploadPhoto uploads an image and returns the photo token to use in PhotoAttach.
func (c *Client) UploadPhoto(ctx context.Context, data []byte, fileName, mimeType string) (string, error) {
	var info struct {
		URL string `json:"url"`
	}
	if err := c.RequestInto(ctx, OpPhotoUpload, map[string]any{"count": 1}, &info); err != nil {
		return "", fmt.Errorf("failed to request photo upload URL: %w", err)
	}
	if info.URL == "" {
		return "", fmt.Errorf("server didn't return a photo upload URL")
	}
	var photoID string
	if parsed, err := url.Parse(info.URL); err == nil {
		q := parsed.Query()
		photoID = q.Get("photos")
		if photoID == "" {
			photoID = q.Get("photoIds")
		}
	}

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	header := make(textproto.MIMEHeader)
	header.Set("Content-Disposition", fmt.Sprintf(`form-data; name="file"; filename=%q`, fileName))
	header.Set("Content-Type", mimeType)
	part, err := writer.CreatePart(header)
	if err != nil {
		return "", err
	}
	if _, err = part.Write(data); err != nil {
		return "", err
	}
	if err = writer.Close(); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, info.URL, &body)
	if err != nil {
		return "", withoutQueries(err)
	}
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("User-Agent", c.cfg.UserAgent.HeaderUserAgent)
	resp, err := c.do(req)
	if err != nil {
		return "", fmt.Errorf("photo upload failed: %w", err)
	}
	defer resp.Body.Close()
	respData, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("photo upload failed with status %d: %s", resp.StatusCode, respData)
	}
	var result struct {
		Photos map[string]struct {
			Token string `json:"token"`
		} `json:"photos"`
	}
	if err = json.Unmarshal(respData, &result); err != nil {
		return "", fmt.Errorf("failed to decode photo upload response: %w", err)
	}
	if photoID != "" {
		if p, ok := result.Photos[photoID]; ok && p.Token != "" {
			return p.Token, nil
		}
	}
	for _, p := range result.Photos {
		if p.Token != "" {
			return p.Token, nil
		}
	}
	return "", fmt.Errorf("photo upload response didn't contain a token")
}

func (c *Client) uploadBinary(ctx context.Context, uploadURL string, data []byte, fileName string, contentRange string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, uploadURL, bytes.NewReader(data))
	if err != nil {
		return withoutQueries(err)
	}
	req.ContentLength = int64(len(data))
	req.Header.Set("Content-Disposition", "attachment; filename="+url.PathEscape(fileName))
	req.Header.Set("Content-Range", contentRange)
	req.Header.Set("Content-Length", strconv.Itoa(len(data)))
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("User-Agent", c.cfg.UserAgent.HeaderUserAgent)
	resp, err := c.do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("upload failed with status %d", resp.StatusCode)
	}
	return nil
}

func (c *Client) waitAttach(ctx context.Context, ch chan struct{}) {
	// The server sends NOTIF_ATTACH once the upload has been processed. If it
	// doesn't arrive in time, try sending anyway: SendMessage retries on
	// "attachment.not.ready".
	select {
	case <-ch:
	case <-time.After(60 * time.Second):
		c.log.Warn().Msg("Timed out waiting for attachment processing notification")
	case <-ctx.Done():
	}
}

// UploadFile uploads a generic file and returns the file ID to use in FileAttach.
func (c *Client) UploadFile(ctx context.Context, data []byte, fileName string) (Int, error) {
	var resp struct {
		Info []uploadInfo `json:"info"`
	}
	if err := c.RequestInto(ctx, OpFileUpload, map[string]any{"count": 1}, &resp); err != nil {
		return 0, fmt.Errorf("failed to request file upload URL: %w", err)
	}
	if len(resp.Info) == 0 || resp.Info[0].URL == "" {
		return 0, fmt.Errorf("server didn't return a file upload URL")
	}
	info := resp.Info[0]
	ch := c.registerAttachWaiter("file", info.FileID)
	defer c.removeAttachWaiter("file", info.FileID)
	contentRange := fmt.Sprintf("0-%d/%d", len(data)-1, len(data))
	if err := c.uploadBinary(ctx, info.URL, data, fileName, contentRange); err != nil {
		return 0, fmt.Errorf("file upload failed: %w", err)
	}
	c.waitAttach(ctx, ch)
	return info.FileID, nil
}

// UploadVideo uploads a video and returns the video ID and token to use in VideoAttach.
func (c *Client) UploadVideo(ctx context.Context, data []byte, fileName string) (Int, string, error) {
	var resp struct {
		Info []uploadInfo `json:"info"`
	}
	if err := c.RequestInto(ctx, OpVideoUpload, map[string]any{"count": 1}, &resp); err != nil {
		return 0, "", fmt.Errorf("failed to request video upload URL: %w", err)
	}
	if len(resp.Info) == 0 || resp.Info[0].URL == "" {
		return 0, "", fmt.Errorf("server didn't return a video upload URL")
	}
	info := resp.Info[0]
	ch := c.registerAttachWaiter("video", info.VideoID)
	defer c.removeAttachWaiter("video", info.VideoID)
	contentRange := fmt.Sprintf("bytes 0-%d/%d", len(data)-1, len(data))
	if err := c.uploadBinary(ctx, info.URL, data, fileName, contentRange); err != nil {
		return 0, "", fmt.Errorf("video upload failed: %w", err)
	}
	c.waitAttach(ctx, ch)
	return info.VideoID, info.Token, nil
}
