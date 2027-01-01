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

// Media is a file that's being downloaded. Its Body returns ErrMediaTooLarge where the limit is exceeded.
type Media struct {
	Body        io.ReadCloser
	Size        int64 // 0 if MAX doesn't say
	ContentType string
}

// limitedBody fails when there's more in it than allowed, where io.LimitedReader would just end.
type limitedBody struct {
	io.ReadCloser
	max, left int64
}

func (b *limitedBody) Read(p []byte) (int, error) {
	if int64(len(p)) > b.left+1 {
		p = p[:b.left+1]
	}
	n, err := b.ReadCloser.Read(p)
	if b.left -= int64(n); b.left < 0 {
		return 0, fmt.Errorf("%w (> %d bytes)", ErrMediaTooLarge, b.max)
	}
	return n, err
}

// OpenMedia starts to download a media URL (photo base URL, file URL, sticker URL, ...). The caller
// closes the body. maxSize 0 is no limit.
func (c *Client) OpenMedia(ctx context.Context, mediaURL string, maxSize int64) (*Media, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, mediaURL, nil)
	if err != nil {
		return nil, withoutQueries(err)
	}
	req.Header.Set("User-Agent", c.cfg.UserAgent.HeaderUserAgent)
	req.Header.Set("Origin", c.cfg.Origin)
	req.Header.Set("Referer", c.cfg.Origin+"/")
	resp, err := c.do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		err = fmt.Errorf("unexpected status %d downloading media", resp.StatusCode)
	} else if maxSize > 0 && resp.ContentLength > maxSize {
		err = fmt.Errorf("%w (%d > %d bytes)", ErrMediaTooLarge, resp.ContentLength, maxSize)
	}
	if err != nil {
		_ = resp.Body.Close()
		return nil, err
	}
	media := &Media{Body: resp.Body, Size: max(resp.ContentLength, 0), ContentType: resp.Header.Get("Content-Type")}
	if maxSize > 0 {
		media.Body = &limitedBody{ReadCloser: resp.Body, max: maxSize, left: maxSize}
	}
	return media, nil
}

// Download fetches a media URL into memory, for small files.
func (c *Client) Download(ctx context.Context, mediaURL string, maxSize int64) ([]byte, string, error) {
	media, err := c.OpenMedia(ctx, mediaURL, maxSize)
	if err != nil {
		return nil, "", err
	}
	defer media.Body.Close()
	data, err := io.ReadAll(media.Body)
	if err != nil {
		return nil, "", err
	}
	return data, media.ContentType, nil
}

// ErrEmptyFile is returned for uploads without any data, which MAX has no way to express.
var ErrEmptyFile = errors.New("the file is empty")

// upload sends a file with what has to come before and after it. The file isn't read into memory, and
// can be sent again if the connection breaks at the start.
func (c *Client) upload(ctx context.Context, uploadURL string, before []byte, file io.ReaderAt, size int64, after []byte, header http.Header) (*http.Response, error) {
	if size <= 0 {
		return nil, ErrEmptyFile
	}
	body := func() (io.ReadCloser, error) {
		return io.NopCloser(io.MultiReader(bytes.NewReader(before), io.NewSectionReader(file, 0, size), bytes.NewReader(after))), nil
	}
	first, _ := body()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, uploadURL, first)
	if err != nil {
		return nil, withoutQueries(err)
	}
	req.GetBody = body
	req.ContentLength = int64(len(before)) + size + int64(len(after))
	req.Header = header
	req.Header.Set("User-Agent", c.cfg.UserAgent.HeaderUserAgent)
	return c.do(req)
}

// UploadPhoto uploads an image and returns the photo token to use in PhotoAttach.
func (c *Client) UploadPhoto(ctx context.Context, file io.ReaderAt, size int64, fileName, mimeType string) (string, error) {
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
	// The photo goes between what the writer writes before and after it
	if _, err := writer.CreatePart(header); err != nil {
		return "", err
	}
	start := body.Len()
	if err := writer.Close(); err != nil {
		return "", err
	}
	resp, err := c.upload(ctx, info.URL, body.Bytes()[:start], file, size, body.Bytes()[start:],
		http.Header{"Content-Type": {writer.FormDataContentType()}})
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

func (c *Client) uploadBinary(ctx context.Context, uploadURL string, file io.ReaderAt, size int64, fileName string, contentRange string) error {
	resp, err := c.upload(ctx, uploadURL, nil, file, size, nil, http.Header{
		"Content-Disposition": {"attachment; filename=" + url.PathEscape(fileName)},
		"Content-Range":       {contentRange},
		"Content-Type":        {"application/octet-stream"},
	})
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
func (c *Client) UploadFile(ctx context.Context, file io.ReaderAt, size int64, fileName string) (Int, error) {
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
	// Without the "bytes" that videos have: that's how MAX's clients do it
	contentRange := fmt.Sprintf("0-%d/%d", size-1, size)
	if err := c.uploadBinary(ctx, info.URL, file, size, fileName, contentRange); err != nil {
		return 0, fmt.Errorf("file upload failed: %w", err)
	}
	c.waitAttach(ctx, ch)
	return info.FileID, nil
}

// UploadVideo uploads a video and returns the video ID and token to use in VideoAttach.
func (c *Client) UploadVideo(ctx context.Context, file io.ReaderAt, size int64, fileName string) (Int, string, error) {
	info, err := c.uploadAV(ctx, "video", map[string]any{"count": 1}, file, size, fileName)
	return info.VideoID, info.Token, err
}

// UploadVoice uploads a voice message (Ogg Opus) and returns the ID and token to use in VoiceAttach. MAX
// takes these where it takes videos.
func (c *Client) UploadVoice(ctx context.Context, file io.ReaderAt, size int64, fileName string) (Int, string, error) {
	info, err := c.uploadAV(ctx, "audio", map[string]any{"count": 1, "type": 2, "uploaderType": 1, "profile": false}, file, size, fileName)
	return info.VideoID, info.Token, err
}

func (c *Client) uploadAV(ctx context.Context, kind string, request map[string]any, file io.ReaderAt, size int64, fileName string) (info uploadInfo, err error) {
	var resp struct {
		Info []uploadInfo `json:"info"`
	}
	if err = c.RequestInto(ctx, OpVideoUpload, request, &resp); err != nil {
		return info, fmt.Errorf("failed to request %s upload URL: %w", kind, err)
	}
	if len(resp.Info) == 0 || resp.Info[0].URL == "" {
		return info, fmt.Errorf("server didn't return a %s upload URL", kind)
	}
	info = resp.Info[0]
	ch := c.registerAttachWaiter(kind, info.VideoID)
	defer c.removeAttachWaiter(kind, info.VideoID)
	contentRange := fmt.Sprintf("bytes 0-%d/%d", size-1, size)
	if err = c.uploadBinary(ctx, info.URL, file, size, fileName, contentRange); err != nil {
		return info, fmt.Errorf("%s upload failed: %w", kind, err)
	}
	if kind == "video" { // it isn't known whether MAX says so for voice messages: SendMessage waits if it has to
		c.waitAttach(ctx, ch)
	}
	return info, nil
}
