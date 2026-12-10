package handlers_test

import (
	"context"
	"strings"
	"testing"

	"github.com/go-telegram/bot/models"

	"github.com/amiwrpremium/macontrol/internal/telegram/handlers"
)

// chatlessCallbackData lists every callback whose handler needs the
// chat it was tapped in (to install a flow, send a photo, or drive
// the music refresher).
var chatlessCallbackData = []string{
	"snd:set",
	"pwr:keepawake",
	"dsp:set",
	"wif:join",
	"sys:kill",
	"med:shot",
	"med:photo",
	"med:record",
	"ntf:send",
	"ntf:say",
	"tls:clip:set",
	"tls:tz-search:Europe",
	"tls:tz-type",
	"tls:sc-search",
	"tls:sc-type",
	"mus:open",
	"mus:refresh",
	"mus:play",
	"mus:seek",
	"mus:vol-up",
	"mus:vol-mute",
}

// TestCallbacks_WithoutChat_AnswerWithToast taps each of those
// buttons on an inline-mode message, where the callback carries an
// inline_message_id and no message. The handler must not panic; it
// must answer the query once with an explanatory toast and return
// an error, without installing a flow or sending anything.
func TestCallbacks_WithoutChat_AnswerWithToast(t *testing.T) {
	t.Parallel()
	for _, data := range chatlessCallbackData {
		t.Run(data, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			u := &models.Update{CallbackQuery: &models.CallbackQuery{
				ID:              "cb",
				Data:            data,
				From:            models.User{ID: 42},
				InlineMessageID: "inline-1",
			}}

			err := handlers.NewCallbackRouter().Handle(context.Background(), h.Deps, u)
			if err == nil {
				t.Fatal("expected an error for a callback without a chat")
			}

			answers := h.Recorder.ByMethod("answerCallbackQuery")
			if len(answers) != 1 {
				t.Fatalf("answerCallbackQuery called %d times, want exactly 1", len(answers))
			}
			if !strings.Contains(answers[0].Fields["text"], "/menu") {
				t.Errorf("toast = %q, want a pointer to /menu", answers[0].Fields["text"])
			}
			if got := h.Deps.FlowReg.Size(); got != 0 {
				t.Errorf("%d flows installed, want none", got)
			}
			if calls := h.Recorder.Calls(); len(calls) != 1 {
				t.Errorf("unexpected Telegram calls besides the toast: %+v", calls)
			}
		})
	}
}

// TestCallbacks_InaccessibleMessage_UsesReportedChat taps a
// flow-opening button on a message the bot can no longer read.
// Telegram still reports the chat, so the flow opens there.
func TestCallbacks_InaccessibleMessage_UsesReportedChat(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	u := &models.Update{CallbackQuery: &models.CallbackQuery{
		ID:   "cb",
		Data: "snd:set",
		From: models.User{ID: 42},
		Message: models.MaybeInaccessibleMessage{
			Type: models.MaybeInaccessibleMessageTypeInaccessibleMessage,
			InaccessibleMessage: &models.InaccessibleMessage{
				Chat:      models.Chat{ID: 42, Type: "private"},
				MessageID: 100,
			},
		},
	}}

	if err := handlers.NewCallbackRouter().Handle(context.Background(), h.Deps, u); err != nil {
		t.Fatal(err)
	}
	if _, ok := h.Deps.FlowReg.Active(42); !ok {
		t.Fatal("expected the flow to be installed for the reported chat")
	}
	sends := h.Recorder.ByMethod("sendMessage")
	if len(sends) != 1 || sends[0].Fields["chat_id"] != "42" {
		t.Fatalf("expected one prompt sent to chat 42, got %+v", sends)
	}
}
