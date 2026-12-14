// Package tg is a thin adapter over the Telegram Bot API (long polling only).
package tg

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"
)

// Button is an inline keyboard button. A non-empty URL makes it a URL button;
// otherwise Data is the callback data (<=64 bytes).
type Button struct{ Text, Data, URL string }

// Keyboard is an inline keyboard. nil = leave as is; empty non-nil = remove.
type Keyboard [][]Button

type Msg struct {
	Topic    int
	ReplyTo  int
	HTML     string
	Keyboard Keyboard
}

type Update struct {
	ChatID   int64
	Callback *Callback
	Reaction *Reaction
}

type Callback struct {
	ID        string
	MessageID int
	Data      string
	From      string
}

// Reaction lists the emoji newly added by From on MessageID.
type Reaction struct {
	MessageID int
	Added     []string
	From      string
}

type Client interface {
	Send(ctx context.Context, m Msg) (msgID int, err error)
	Edit(ctx context.Context, msgID int, html string, kb Keyboard) error
	AnswerCallback(ctx context.Context, id, text string) error
	// Updates starts long polling on first call and returns the channel,
	// which is closed when ctx ends.
	Updates(ctx context.Context) <-chan Update
}

const maxRetries = 3

type client struct {
	b      *bot.Bot
	chatID int64
	sleep  func(ctx context.Context, d time.Duration) error

	once sync.Once
	ch   chan Update
}

// New creates a Telegram client bound to chatID.
func New(token string, chatID int64) (Client, error) {
	return newClient(token, chatID)
}

func newClient(token string, chatID int64, opts ...bot.Option) (*client, error) {
	c := &client{chatID: chatID, sleep: sleepCtx, ch: make(chan Update, 64)}
	all := append([]bot.Option{
		bot.WithAllowedUpdates(bot.AllowedUpdates{"message", "callback_query", "message_reaction"}),
		bot.WithDefaultHandler(c.handle),
		bot.WithErrorsHandler(func(err error) { slog.Error("telegram", "err", err) }),
	}, opts...)
	b, err := bot.New(token, all...)
	if err != nil {
		return nil, err
	}
	c.b = b
	return c, nil
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *client) Send(ctx context.Context, m Msg) (int, error) {
	p := &bot.SendMessageParams{
		ChatID:             c.chatID,
		MessageThreadID:    m.Topic,
		Text:               m.HTML,
		ParseMode:          models.ParseModeHTML,
		LinkPreviewOptions: &models.LinkPreviewOptions{IsDisabled: ptr(true)},
	}
	if m.ReplyTo != 0 {
		p.ReplyParameters = &models.ReplyParameters{MessageID: m.ReplyTo, AllowSendingWithoutReply: true}
	}
	if m.Keyboard != nil {
		p.ReplyMarkup = markup(m.Keyboard)
	}
	var id int
	err := c.retry(ctx, func() error {
		msg, err := c.b.SendMessage(ctx, p)
		if err != nil {
			return err
		}
		id = msg.ID
		return nil
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

func (c *client) Edit(ctx context.Context, msgID int, html string, kb Keyboard) error {
	p := &bot.EditMessageTextParams{
		ChatID:             c.chatID,
		MessageID:          msgID,
		Text:               html,
		ParseMode:          models.ParseModeHTML,
		LinkPreviewOptions: &models.LinkPreviewOptions{IsDisabled: ptr(true)},
	}
	if kb != nil {
		p.ReplyMarkup = markup(kb)
	}
	err := c.retry(ctx, func() error {
		_, err := c.b.EditMessageText(ctx, p)
		return err
	})
	if err != nil && strings.Contains(err.Error(), "message is not modified") {
		return nil
	}
	return err
}

func (c *client) AnswerCallback(ctx context.Context, id, text string) error {
	return c.retry(ctx, func() error {
		_, err := c.b.AnswerCallbackQuery(ctx, &bot.AnswerCallbackQueryParams{CallbackQueryID: id, Text: text})
		return err
	})
}

// retry runs fn, honoring Telegram 429 retry_after up to maxRetries times.
func (c *client) retry(ctx context.Context, fn func() error) error {
	for attempt := 0; ; attempt++ {
		err := fn()
		var tm *bot.TooManyRequestsError
		if err == nil || !errors.As(err, &tm) || attempt >= maxRetries {
			return err
		}
		if serr := c.sleep(ctx, time.Duration(tm.RetryAfter)*time.Second); serr != nil {
			return fmt.Errorf("%w (while waiting to retry: %v)", err, serr)
		}
	}
}

func (c *client) Updates(ctx context.Context) <-chan Update {
	c.once.Do(func() {
		go func() {
			defer close(c.ch)
			c.b.Start(ctx) // returns when ctx ends, after handlers finish
		}()
	})
	return c.ch
}

func (c *client) handle(ctx context.Context, _ *bot.Bot, u *models.Update) {
	var out Update
	switch {
	case u.CallbackQuery != nil:
		cq := u.CallbackQuery
		var chat int64
		var mid int
		switch {
		case cq.Message.Message != nil:
			chat, mid = cq.Message.Message.Chat.ID, cq.Message.Message.ID
		case cq.Message.InaccessibleMessage != nil:
			chat, mid = cq.Message.InaccessibleMessage.Chat.ID, cq.Message.InaccessibleMessage.MessageID
		}
		out = Update{ChatID: chat, Callback: &Callback{ID: cq.ID, MessageID: mid, Data: cq.Data, From: userName(&cq.From)}}
	case u.MessageReaction != nil:
		r := u.MessageReaction
		out = Update{ChatID: r.Chat.ID, Reaction: &Reaction{
			MessageID: r.MessageID,
			Added:     addedEmoji(r.OldReaction, r.NewReaction),
			From:      userName(r.User),
		}}
	default:
		return
	}
	if out.ChatID != c.chatID {
		return
	}
	select {
	case c.ch <- out:
	case <-ctx.Done():
	}
}

func userName(u *models.User) string {
	if u == nil {
		return ""
	}
	if u.FirstName != "" {
		return u.FirstName
	}
	return u.Username
}

func addedEmoji(old, cur []models.ReactionType) []string {
	had := map[string]bool{}
	for _, r := range old {
		if r.Type == models.ReactionTypeTypeEmoji && r.ReactionTypeEmoji != nil {
			had[r.ReactionTypeEmoji.Emoji] = true
		}
	}
	var added []string
	for _, r := range cur {
		if r.Type == models.ReactionTypeTypeEmoji && r.ReactionTypeEmoji != nil && !had[r.ReactionTypeEmoji.Emoji] {
			added = append(added, r.ReactionTypeEmoji.Emoji)
		}
	}
	return added
}

func markup(kb Keyboard) *models.InlineKeyboardMarkup {
	rows := make([][]models.InlineKeyboardButton, 0, len(kb))
	for _, row := range kb {
		r := make([]models.InlineKeyboardButton, 0, len(row))
		for _, b := range row {
			btn := models.InlineKeyboardButton{Text: b.Text}
			if b.URL != "" {
				btn.URL = b.URL
			} else {
				btn.CallbackData = b.Data
			}
			r = append(r, btn)
		}
		rows = append(rows, r)
	}
	return &models.InlineKeyboardMarkup{InlineKeyboard: rows}
}

func ptr[T any](v T) *T { return &v }
