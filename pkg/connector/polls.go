// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package connector

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/commands"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/event"

	"github.com/3apa3a-b-ta3e/matrix-max-puppet/pkg/maxclient"
)

// Matrix clients count the votes in the room. Those given in MAX aren't there: MAX only tells how many
// there are, and sends nothing when there are more. So polls from MAX say that their results are hidden,
// which keeps clients from showing wrong ones, and the bridge tells them in a notice after a vote and when
// asked with a command. Closed polls are bridged as text, with their results.

var _ bridgev2.PollHandlingNetworkAPI = (*MaxClient)(nil)

// Matrix clients ignore what is above this.
const maxPollAnswers = 20

// PollMetadata is what's needed to vote in a poll.
type PollMetadata struct {
	ID int64 `json:"id"`
	// Answers has the MAX ID for each answer's ID in Matrix.
	Answers map[string]int64 `json:"answers"`
}

// convertPoll returns a part with a poll, or a text if it can't be a poll in Matrix.
func convertPoll(poll *maxclient.Poll) (*bridgev2.ConvertedMessagePart, string) {
	if poll.ID == 0 || poll.Settings&maxclient.PollClosed != 0 || len(poll.Answers) > maxPollAnswers {
		return nil, pollText(poll)
	}
	meta := &PollMetadata{ID: int64(poll.ID), Answers: make(map[string]int64)}
	start := event.PollStart{Kind: "org.matrix.msc3381.poll.undisclosed", MaxSelections: 1, Question: event.MSC1767Message{Text: poll.Title}}
	if poll.Settings&maxclient.PollMultiselect != 0 {
		start.MaxSelections = len(poll.Answers)
	}
	for _, answer := range poll.Answers {
		id := strconv.FormatInt(int64(answer.ID), 10)
		meta.Answers[id] = int64(answer.ID)
		start.Answers = append(start.Answers, event.PollOption{ID: id, MSC1767Message: event.MSC1767Message{Text: answer.Text}})
	}
	// For clients that don't know polls. Without the numbers, which would stay as they are now.
	question := *poll
	question.State = nil
	fallback := pollText(&question)
	return &bridgev2.ConvertedMessagePart{
		Type:    event.EventUnstablePollStart,
		Content: &event.MessageEventContent{MsgType: event.MsgText, Body: fallback, Mentions: &event.Mentions{}},
		Extra: map[string]any{
			"org.matrix.msc1767.text":       fallback,
			"org.matrix.msc3381.poll.start": start,
		},
		DBMetadata: &MessageMetadata{Poll: meta},
	}, ""
}

// pollKey is the attachKey of a poll.
func pollKey(poll *maxclient.Poll) string {
	return fmt.Sprintf("%s:%d", maxclient.AttachPoll, int64(poll.ID))
}

// pollText returns a poll as text, with the results if there are any to be seen.
func pollText(poll *maxclient.Poll) string {
	lines := []string{"📊 " + poll.Title}
	votes := make(map[maxclient.Int]maxclient.Int)
	if poll.State != nil {
		for _, result := range poll.State.Results {
			votes[result.AnswerID] = result.Votes
		}
	}
	for _, answer := range poll.Answers {
		line := "• " + answer.Text
		if len(votes) > 0 {
			line += fmt.Sprintf(": %d", votes[answer.ID])
		}
		lines = append(lines, line)
	}
	var end []string
	if poll.State != nil && (poll.State.Total > 0 || len(votes) > 0) {
		end = append(end, fmt.Sprintf("Votes: %d", poll.State.Total))
	}
	if poll.Settings&maxclient.PollClosed != 0 {
		end = append(end, "the poll is closed")
	}
	if len(end) > 0 {
		lines = append(lines, strings.Join(end, ", "))
	}
	return strings.Join(lines, "\n")
}

// pollIn returns the poll in a message, or nil.
func pollIn(msg *maxclient.Message) *maxclient.Poll {
	attaches := msg.Attaches
	if msg.Link != nil && msg.Link.Type == maxclient.LinkTypeForward && msg.Link.Message != nil {
		attaches = slices.Concat(attaches, msg.Link.Message.Attaches)
	}
	for _, att := range attaches {
		if att.Poll != nil {
			return att.Poll
		}
	}
	return nil
}

var errNoPoll = errors.New("there's no poll in this message")

func fetchPoll(ctx context.Context, cli *maxclient.Client, chatID, messageID int64) (*maxclient.Poll, error) {
	messages, err := cli.GetMessages(ctx, chatID, messageID)
	if err != nil {
		return nil, err
	}
	for _, msg := range messages {
		if int64(msg.ID) == messageID {
			if poll := pollIn(msg); poll != nil {
				return poll, nil
			}
		}
	}
	return nil, errNoPoll
}

// HandleMatrixPollStart makes a poll in MAX. Its answers can be changed, like in Matrix, and who voted for
// what can be seen, as the votes in a Matrix room can. MAX has no polls whose results are hidden until the end.
func (mc *MaxClient) HandleMatrixPollStart(ctx context.Context, msg *bridgev2.MatrixPollStart) (*bridgev2.MatrixMessageResponse, error) {
	cli, err := mc.requireClient()
	if err != nil {
		return nil, err
	}
	chatID, err := parsePortalID(msg.Portal.ID)
	if err != nil {
		return nil, err
	}
	start := msg.Content.PollStart
	title := strings.TrimSpace(start.Question.GetText())
	if title == "" || len(start.Answers) == 0 {
		return nil, refused("a poll needs a question and answers")
	}
	answers := make([]string, len(start.Answers))
	for i := range start.Answers {
		answers[i] = start.Answers[i].GetText()
	}
	settings := maxclient.PollRevote
	if start.MaxSelections > 1 {
		settings |= maxclient.PollMultiselect
	}
	params := maxclient.SendMessageParams{
		ChatID: chatID, Notify: true, Cid: maxclient.NextCid(),
		Attaches: []maxclient.SendAttach{maxclient.NewPoll(title, answers, settings)},
	}
	if msg.ReplyTo != nil {
		if replyID, err := parseMessageID(msg.ReplyTo.ID); err == nil {
			params.ReplyTo = replyID
		}
	}

	mc.catchUpBeforeSending(ctx, msg.Portal, chatID)
	txnID := networkid.TransactionID(strconv.FormatInt(params.Cid, 10))
	msg.AddPendingToIgnore(txnID) // the echo, see HandleMatrixMessage
	sent, err := cli.SendMessage(ctx, params)
	if err != nil {
		return nil, err
	}
	mc.noteMissed(ctx, msg.Portal, chatID)

	poll := pollIn(sent)
	if poll == nil || poll.ID == 0 {
		poll, err = fetchPoll(ctx, cli, chatID, int64(sent.ID))
	}
	meta := &MessageMetadata{}
	if err == nil && len(poll.Answers) == len(start.Answers) {
		meta.Attach = pollKey(poll)
		meta.Poll = &PollMetadata{ID: int64(poll.ID), Answers: make(map[string]int64)}
		for i, answer := range poll.Answers {
			meta.Poll.Answers[start.Answers[i].ID] = int64(answer.ID)
		}
	} else {
		zerolog.Ctx(ctx).Warn().Err(err).Msg("Failed to get the IDs of a new poll in MAX, so nobody can vote in it from Matrix")
	}
	return mc.sentResponse(chatID, sent, txnID, meta), nil
}

// sentResponse is for a message that was just sent to MAX.
func (mc *MaxClient) sentResponse(chatID int64, sent *maxclient.Message, txnID networkid.TransactionID, meta *MessageMetadata) *bridgev2.MatrixMessageResponse {
	timestamp := time.UnixMilli(int64(sent.Time))
	if sent.Time == 0 {
		timestamp = time.Now()
	}
	return &bridgev2.MatrixMessageResponse{
		DB: &database.Message{
			Metadata:  meta,
			ID:        makeMessageID(chatID, int64(sent.ID)),
			SenderID:  makeUserID(mc.selfID),
			Timestamp: timestamp,
		},
		RemovePending: txnID,
	}
}

// HandleMatrixPollVote votes in a poll in MAX.
func (mc *MaxClient) HandleMatrixPollVote(ctx context.Context, msg *bridgev2.MatrixPollVote) (*bridgev2.MatrixMessageResponse, error) {
	cli, err := mc.requireClient()
	if err != nil {
		return nil, err
	}
	chatID, err := parsePortalID(msg.Portal.ID)
	if err != nil {
		return nil, err
	}
	messageID, err := parseMessageID(msg.VoteTo.ID)
	if err != nil {
		return nil, err
	}
	meta := messageMeta(msg.VoteTo).Poll
	if meta == nil {
		return nil, refused("the bridge doesn't know this poll well enough to vote in it. Open MAX to vote")
	}
	var answers []int64
	for _, id := range msg.Content.Response.Answers {
		answer, ok := meta.Answers[id]
		if !ok {
			return nil, refused("the poll has no such answer")
		}
		if !slices.Contains(answers, answer) {
			answers = append(answers, answer)
		}
	}
	state, err := cli.SendVote(ctx, chatID, messageID, meta.ID, answers)
	var refusal *maxclient.Error
	if errors.As(err, &refusal) && !refusal.IsRateLimit() {
		return nil, refused("MAX didn't take the vote: %w", err)
	} else if err != nil {
		return nil, err
	}
	if len(answers) > 0 {
		// In MAX too, the results are shown after voting
		poll, err := fetchPoll(ctx, cli, chatID, messageID)
		if err != nil {
			zerolog.Ctx(ctx).Warn().Err(err).Msg("Failed to get the results of a poll after voting")
		} else {
			if state != nil && len(state.Results) > 0 {
				poll.State = state
			}
			if poll.State != nil && len(poll.State.Results) > 0 {
				mc.sendNotice(ctx, msg.Portal, pollText(poll))
			}
		}
	}
	// No message to save: one with the poll's ID would be taken for the poll, and others have no ID in MAX.
	// bridgev2 logs that as an error, and does everything else.
	return &bridgev2.MatrixMessageResponse{}, nil
}

var pollResultsCommand = &commands.FullHandler{
	Func: showPollResults,
	Name: "poll-results",
	Help: commands.HelpMeta{
		Section:     commands.HelpSectionChats,
		Description: "Show how many votes a poll in MAX has. Send this as a reply to the poll",
	},
	RequiresPortal: true,
	RequiresLogin:  true,
}

func showPollResults(ce *commands.Event) {
	if ce.ReplyTo == "" {
		ce.Reply("Send this command as a reply to a poll.")
		return
	}
	text, err := pollResults(ce)
	if err != nil {
		ce.Log.Err(err).Msg("Failed to get the results of a poll")
		ce.ReplyAdvanced(fmt.Sprintf("Failed to get the results: %v", err), false, false)
		return
	}
	ce.ReplyAdvanced(text, false, false)
}

func pollResults(ce *commands.Event) (string, error) {
	target, err := ce.Bridge.DB.Message.GetPartByMXID(ce.Ctx, ce.ReplyTo)
	if err != nil {
		return "", err
	} else if target == nil || target.Room != ce.Portal.PortalKey {
		return "", errNoPoll
	}
	login, _, err := ce.Portal.FindPreferredLogin(ce.Ctx, ce.User, false)
	if err != nil {
		return "", err
	}
	mc, ok := login.Client.(*MaxClient)
	if !ok {
		return "", bridgev2.ErrNotLoggedIn
	}
	cli, err := mc.requireClient()
	if err != nil {
		return "", err
	}
	chatID, err := parsePortalID(ce.Portal.ID)
	if err != nil {
		return "", err
	}
	messageID, err := parseMessageID(target.ID)
	if err != nil {
		return "", err
	}
	poll, err := fetchPoll(ce.Ctx, cli, chatID, messageID)
	if err != nil {
		return "", err
	}
	text := pollText(poll)
	if poll.State == nil || len(poll.State.Results) == 0 {
		text += "\n(MAX doesn't show how the votes are divided yet. It may do so after you have voted.)"
	}
	return text, nil
}
