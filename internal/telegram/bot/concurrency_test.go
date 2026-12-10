package bot

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path"
	"strconv"
	"sync"
	"testing"
	"time"

	tgbot "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/amiwrpremium/macontrol/internal/domain/music"
	"github.com/amiwrpremium/macontrol/internal/domain/sound"
	"github.com/amiwrpremium/macontrol/internal/domain/wifi"
	"github.com/amiwrpremium/macontrol/internal/runner"
	"github.com/amiwrpremium/macontrol/internal/telegram/flows"
	"github.com/amiwrpremium/macontrol/internal/telegram/musicrefresh"
)

// TestDispatch_DoesNotWriteBot runs dispatch on many goroutines,
// as the upstream library does, while another goroutine reads
// d.Bot. dispatch must leave d.Bot alone: it is written once by
// New, and any later write races with readers such as the
// daemon's boot ping. Fails under -race if dispatch writes it.
func TestDispatch_DoesNotWriteBot(t *testing.T) {
	t.Parallel()
	d := newTestDeps()
	perCall := newRealBot(t)

	stop := make(chan struct{})
	var readers sync.WaitGroup
	readers.Add(1)
	go func() {
		defer readers.Done()
		for {
			select {
			case <-stop:
				return
			default:
				_ = d.Bot
			}
		}
	}()

	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d.dispatch(context.Background(), perCall, &models.Update{
				CallbackQuery: &models.CallbackQuery{Data: "snd:refresh", From: models.User{ID: 42}},
			})
		}()
	}
	wg.Wait()
	close(stop)
	readers.Wait()

	if d.Bot != nil {
		t.Fatal("dispatch must not assign d.Bot")
	}
}

// TestDispatch_ConcurrentMessagesReachFlowSerially sends several
// plain-text messages for one chat at once while a Wi-Fi join
// flow is active. The flow keeps its SSID and phase in plain
// fields, so the registry must serialise Handle calls (fails
// under -race otherwise) and must stop feeding the flow once it
// reports Done (otherwise later messages trigger more joins).
func TestDispatch_ConcurrentMessagesReachFlowSerially(t *testing.T) {
	t.Parallel()
	fake := runner.NewFake() // no rules: every Join fails at its first runner call
	reg := flows.NewRegistry(time.Minute)
	reg.Install(42, flows.NewJoinWifi(wifi.New(fake)))

	d := newTestDeps()
	d.Bot = newRealBot(t)
	d.Flows = reg

	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d.dispatch(context.Background(), d.Bot, &models.Update{
				Message: &models.Message{
					Text: "net-" + strconv.Itoa(i),
					From: &models.User{ID: 42},
					Chat: models.Chat{ID: 42},
				},
			})
		}()
	}
	wg.Wait()

	if got := len(fake.Calls()); got > 1 {
		t.Fatalf("Join ran %d times; a finished flow must not handle more input", got)
	}
}

// TestNew_WiresBotAndMusicRefresh checks that New stores the
// client on d.Bot and hands the same client to the music
// refresher before returning, so refresher sessions can edit
// messages without anyone polling for d.Bot first.
func TestNew_WiresBotAndMusicRefresh(t *testing.T) {
	t.Parallel()
	var (
		mu      sync.Mutex
		methods []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		methods = append(methods, path.Base(r.URL.Path))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1,"date":1,"chat":{"id":42,"type":"private"}}}`))
	}))
	t.Cleanup(srv.Close)

	f := runner.NewFake().
		On("nowplaying-cli get title album artist duration elapsedTime playbackRate contentItemIdentifier",
			"Song\nAlbum\nArtist\n200\n100\n0\nid-1\n", nil).
		On("osascript", "60,false", nil)
	mr := musicrefresh.NewManager(music.New(f), sound.New(f), slog.New(slog.DiscardHandler))
	mr.SetTick(5 * time.Millisecond)
	mr.SetMax(time.Minute)

	d := newTestDeps()
	d.MusicRefresh = mr
	b, err := New("test-token-12345:AAA", d, tgbot.WithServerURL(srv.URL), tgbot.WithSkipGetMe())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if d.Bot == nil || d.Bot != b {
		t.Fatal("New must store the client it returns on d.Bot")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	mr.Start(ctx, 42, 7, music.NowPlaying{TrackID: "id-1"})
	defer mr.Stop(42)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		for _, m := range methods {
			if m == "editMessageCaption" {
				mu.Unlock()
				return
			}
		}
		mu.Unlock()
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("music refresher never edited: New did not wire it with the client")
}
