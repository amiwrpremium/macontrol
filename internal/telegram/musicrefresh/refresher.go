// Package musicrefresh owns the per-chat live-refresh goroutines
// that keep the 🎵 Music dashboard's photo caption in sync with
// the player's actual position every 5 seconds.
//
// The refresher exists because the bot has no "user is currently
// looking at this message" signal from Telegram — the only way
// to deliver a live progress bar is to edit the message
// periodically until we have a reason to stop. Reasons to stop:
//
//   - The user navigates away (any non-music callback fires —
//     the dispatcher in the handlers package calls
//     [Manager.Stop] for the chat).
//   - The 10-minute hard cap elapses (so a forgotten chat
//     doesn't spam edits forever).
//   - The daemon's parent context is cancelled (shutdown).
//
// Public surface:
//
//   - [Manager] — the per-process singleton stored on
//     bot.Deps.MusicRefresh.
//   - [NewManager] — constructor; bot pointer is wired later via
//     [Manager.SetBot] because the Manager is built before the
//     Telegram client (bot.New calls SetBot once the client
//     exists).
//   - [Manager.Start] / [Manager.Stop] / [Manager.Touch] — the
//     handler-facing API.
//   - [Placeholder] — the embedded fallback PNG used when
//     nowplaying-cli reports no artwork.
package musicrefresh

import (
	"bytes"
	"context"
	"log/slog"
	"sync"
	"time"

	tgbot "github.com/go-telegram/bot"
	"github.com/go-telegram/bot/models"

	"github.com/amiwrpremium/macontrol/internal/domain/music"
	"github.com/amiwrpremium/macontrol/internal/domain/sound"
	"github.com/amiwrpremium/macontrol/internal/telegram/keyboards"
)

// DefaultTickInterval is the per-chat refresh cadence in
// production. 5 s comfortably stays under Telegram's 1-edit-
// per-second-per-message rate limit and matches the user-spec.
const DefaultTickInterval = 5 * time.Second

// DefaultMaxDuration is the hard cap on a single Music session.
// Once a session has been running this long it self-terminates
// even if the user is still looking at the dashboard. Keeps a
// forgotten chat from racking up 17 280 edits per day.
const DefaultMaxDuration = 10 * time.Minute

// Manager owns the per-chat live-refresh goroutines for the 🎵
// Music dashboard. One Manager per process; sessions are keyed
// by chat ID.
//
// Lifecycle:
//   - Constructed once at daemon startup via [NewManager],
//     stored on bot.Deps.MusicRefresh.
//   - The bot pointer is wired later via [Manager.SetBot], which
//     bot.New calls as soon as the Telegram client is built and
//     before any update (and so any session) can start.
//   - [Manager.Start] is called from handleMusicOpen after the
//     initial sendPhoto succeeds.
//   - [Manager.Stop] is called from the callback router whenever
//     a non-music callback fires for a chat that has an active
//     session.
//
// Concurrency:
//   - Public methods serialise on mu. A session's immutable
//     fields (msgID, deadline, max, done) are set before its
//     goroutine starts; its mutable tick state (trackID) is
//     guarded by the session's own tickMu, which also keeps a
//     [Manager.Refresh] from ticking concurrently with the
//     session goroutine.
//
// Field roles:
//   - mu serialises every access to active, bot, tick, max, and
//     each session's touched slot.
//   - active maps chat ID to its current session.
//   - music / sound are the read-side data sources for tick
//     re-renders.
//   - tick / max are the configurable cadence + cap; defaulted
//     to [DefaultTickInterval] / [DefaultMaxDuration] in
//     production but overridable for tests.
//   - bot is the Telegram client; ticks call EditMessageCaption
//     / EditMessageMedia through it. Read under mu so SetBot
//     can swap it in race-free.
//   - log captures tick errors at WARN — a failing edit (e.g.
//     Telegram 429 throttle) shouldn't kill the session, just
//     skip a tick.
type Manager struct {
	mu     sync.Mutex
	active map[int64]*session

	musicSvc *music.Service
	soundSvc *sound.Service
	bot      *tgbot.Bot
	log      *slog.Logger

	tick time.Duration
	max  time.Duration
}

// session is one chat's active refresher, driven by the
// goroutine spawned in [Manager.Start]. The Manager keeps the
// pointer in active for [Manager.Stop] / [Manager.Touch] /
// [Manager.Refresh]; the pointer's identity is what tells an
// exiting goroutine whether active still holds its own session.
type session struct {
	// cancel, stopped, msgID, deadline, and max are set before
	// the goroutine starts and never written again.
	cancel   context.CancelFunc
	stopped  <-chan struct{}
	msgID    int
	deadline time.Time
	max      time.Duration

	// done is closed when the session goroutine returns.
	done chan struct{}

	// tickMu serialises tickOnce calls for this session (the
	// goroutine's own ticks and [Manager.Refresh]) and guards
	// trackID.
	tickMu  sync.Mutex
	trackID string

	// touched is set by Manager.Touch to push freshly-fetched
	// state into the next tick without spawning a redundant
	// nowplaying-cli call. Nil when no fresh state is queued.
	// Guarded by Manager.mu.
	touched *touched
}

// touched is the queued-state payload [Manager.Touch] hands to
// the goroutine. The goroutine consumes it on the next tick and
// clears the slot.
type touched struct {
	np  music.NowPlaying
	vol sound.State
}

// NewManager returns a [Manager] with default tick + cap. The
// bot pointer must be wired via [Manager.SetBot] before any
// session starts editing; that's normally done by the daemon
// after [tgbot.Bot.Start] populates bot.Deps.Bot.
//
// Pass [music.New] / [sound.New] in production; pass services
// backed by [runner.NewFake] in tests.
func NewManager(musicSvc *music.Service, soundSvc *sound.Service, log *slog.Logger) *Manager {
	if log == nil {
		log = slog.Default()
	}
	return &Manager{
		active:   map[int64]*session{},
		musicSvc: musicSvc,
		soundSvc: soundSvc,
		log:      log,
		tick:     DefaultTickInterval,
		max:      DefaultMaxDuration,
	}
}

// SetBot wires the Telegram client. Called by bot.New right
// after the client is built. Safe to call multiple times
// (overwrites the previous pointer).
func (m *Manager) SetBot(b *tgbot.Bot) {
	m.mu.Lock()
	m.bot = b
	m.mu.Unlock()
}

// SetTick overrides [DefaultTickInterval]. Used by tests for
// fast-iteration runs; production code should not call this.
func (m *Manager) SetTick(d time.Duration) {
	m.mu.Lock()
	m.tick = d
	m.mu.Unlock()
}

// SetMax overrides [DefaultMaxDuration]. Used by tests to
// exercise the hard-cap branch quickly; production code should
// not call this.
func (m *Manager) SetMax(d time.Duration) {
	m.mu.Lock()
	m.max = d
	m.mu.Unlock()
}

// Start spawns a refresher goroutine for chatID that will
// edit msgID's caption every tick interval until cancelled or
// the deadline elapses.
//
// Behavior:
//   - Cancels any pre-existing session for chatID before
//     installing the new one.
//   - The initial NowPlaying snapshot is used to seed
//     trackID-change detection on the first tick.
//   - The goroutine inherits a child context derived from
//     ctx; cancelling ctx (e.g. on daemon shutdown) cancels
//     every session.
//   - SetBot must have been called before Start; otherwise
//     ticks log "no bot wired" at WARN and skip the edit
//     (the session itself stays alive).
func (m *Manager) Start(ctx context.Context, chatID int64, msgID int, initial music.NowPlaying) {
	m.mu.Lock()
	if old, ok := m.active[chatID]; ok {
		old.cancel()
	}
	sessCtx, cancel := context.WithCancel(ctx)
	s := &session{
		cancel:   cancel,
		stopped:  sessCtx.Done(),
		msgID:    msgID,
		trackID:  initial.TrackID,
		deadline: time.Now().Add(m.max),
		max:      m.max,
		done:     make(chan struct{}),
	}
	m.active[chatID] = s
	tickInterval := m.tick
	m.mu.Unlock()

	go m.run(sessCtx, chatID, s, tickInterval)
}

// Stop cancels the active session for chatID. No-op when no
// session exists for that chat. Returns true when a session
// was actually present and cancelled.
func (m *Manager) Stop(chatID int64) bool {
	m.mu.Lock()
	s, ok := m.active[chatID]
	if ok {
		delete(m.active, chatID)
	}
	m.mu.Unlock()
	if !ok {
		return false
	}
	s.cancel()
	return true
}

// Touch pushes a fresh NowPlaying + sound.State into the
// session's next-tick slot, used by handlers that just changed
// state (play, pause, vol-up, …) so the user sees the change
// before the regular tick fires. No-op when no session exists.
func (m *Manager) Touch(chatID int64, np music.NowPlaying, vol sound.State) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s, ok := m.active[chatID]
	if !ok {
		return
	}
	s.touched = &touched{np: np, vol: vol}
}

// IsActive reports whether chatID has a running session. Used
// by tests + the dispatcher's debug paths.
func (m *Manager) IsActive(chatID int64) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	_, ok := m.active[chatID]
	return ok
}

// Refresh forces an immediate tick for chatID, bypassing the
// regular interval. Used by handlers right after a state-
// changing action (play, pause, vol-*) so the user sees the
// outcome without waiting up to one tick interval. No-op when
// no session exists for chatID.
//
// The tick runs on the caller's goroutine but under the
// session's tickMu, so it waits for an in-flight regular tick
// instead of racing it, and is skipped if the session was
// stopped in the meantime.
func (m *Manager) Refresh(ctx context.Context, chatID int64) {
	m.mu.Lock()
	s, ok := m.active[chatID]
	m.mu.Unlock()
	if !ok {
		return
	}
	m.tickOnce(ctx, chatID, s)
}

// run is the per-chat goroutine. Polls + edits every tick
// until the context cancels OR the deadline elapses.
//
// Defers s.cancel() so the context derived from the parent
// is always released (Stop calls cancel from outside the
// goroutine; the defer makes the natural-exit path equally
// clean and silences gosec's G118 about an unused-looking
// cancel func).
func (m *Manager) run(ctx context.Context, chatID int64, s *session, interval time.Duration) {
	defer close(s.done)
	defer s.cancel()
	t := time.NewTicker(interval)
	defer t.Stop()

	for {
		select {
		case <-ctx.Done():
			m.evict(chatID, s)
			return
		case <-t.C:
			if time.Now().After(s.deadline) {
				m.log.Info("music refresh hit max duration; stopping",
					"chat_id", chatID, "max", s.max)
				m.evict(chatID, s)
				return
			}
			m.tickOnce(ctx, chatID, s)
		}
	}
}

// evict removes s from the active map, but only while it is
// still the session registered for chatID. [Manager.Start]
// replaces a chat's session by cancelling the old one and
// installing a new one; the old goroutine then reaches evict
// with active[chatID] already pointing at the new session,
// which must survive. Cancels nothing (the caller is the
// goroutine that's about to return).
func (m *Manager) evict(chatID int64, s *session) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.active[chatID] == s {
		delete(m.active, chatID)
	}
}

// tickOnce runs one refresh cycle: pops any queued Touch state,
// fetches fresh state otherwise, and emits an editMessageCaption
// (or editMessageMedia on track change).
//
// Holds s.tickMu for the whole cycle, so ticks for one session
// never overlap and trackID is only touched under that lock.
// Returns without editing when the session has been stopped.
func (m *Manager) tickOnce(ctx context.Context, chatID int64, s *session) {
	s.tickMu.Lock()
	defer s.tickMu.Unlock()
	select {
	case <-s.stopped:
		return
	default:
	}

	m.mu.Lock()
	bot := m.bot
	queued := s.touched
	s.touched = nil
	m.mu.Unlock()

	if bot == nil {
		m.log.Warn("music refresh: no bot wired; skipping tick", "chat_id", chatID)
		return
	}

	np, vol, ok := m.snapshotForTick(ctx, chatID, queued)
	if !ok {
		return
	}

	caption := keyboards.MusicCaption(np, vol, true)
	kb := keyboards.MusicKeyboard(np.IsPlaying(), vol.Muted, true)

	if np.TrackID != "" && np.TrackID != s.trackID {
		if m.tryEditMedia(ctx, bot, chatID, s, np, caption, kb) {
			return
		}
		// On artwork-fetch failure fall through to a caption-only edit
		// — better to keep the dashboard live than to abandon the tick.
	}

	if _, err := bot.EditMessageCaption(ctx, &tgbot.EditMessageCaptionParams{
		ChatID:      chatID,
		MessageID:   s.msgID,
		Caption:     caption,
		ParseMode:   models.ParseModeMarkdown,
		ReplyMarkup: kb,
	}); err != nil {
		m.log.Warn("music refresh: editMessageCaption failed",
			"chat_id", chatID, "err", err)
	}
}

// snapshotForTick returns the (np, vol) pair the tick will
// render. Uses a queued Touch payload when present (so the
// next tick after a handler-driven action picks up the post-
// action state without spawning an extra subprocess); falls
// back to fetching from the services otherwise.
//
// Returns ok=false when the music fetch failed, signalling
// the caller to skip the tick entirely. A sound-fetch failure
// only zeroes the volume footer.
func (m *Manager) snapshotForTick(ctx context.Context, chatID int64, queued *touched) (music.NowPlaying, sound.State, bool) {
	if queued != nil {
		return queued.np, queued.vol, true
	}
	np, err := m.musicSvc.Get(ctx)
	if err != nil {
		m.log.Warn("music refresh: get failed; skipping tick",
			"chat_id", chatID, "err", err)
		return music.NowPlaying{}, sound.State{}, false
	}
	vol, err := m.soundSvc.Get(ctx)
	if err != nil {
		m.log.Warn("music refresh: sound.Get failed; skipping volume update",
			"chat_id", chatID, "err", err)
	}
	return np, vol, true
}

// tryEditMedia handles the track-change path: re-fetch with
// artwork, swap the photo via editMessageMedia, and update the
// session's trackID. Returns true when the swap succeeded
// (caller should not also editMessageCaption); false on any
// failure so the caller falls back to a caption-only edit.
// Caller must hold s.tickMu.
func (m *Manager) tryEditMedia(ctx context.Context, bot *tgbot.Bot, chatID int64, s *session, np music.NowPlaying, caption string, kb *models.InlineKeyboardMarkup) bool {
	fresh, err := m.musicSvc.GetWithArtwork(ctx)
	if err != nil || fresh.TrackID != np.TrackID {
		return false
	}
	art := fresh.Artwork
	if len(art) == 0 {
		art = Placeholder
	}
	photo := &models.InputMediaPhoto{
		Media:           "attach://artwork",
		Caption:         caption,
		ParseMode:       models.ParseModeMarkdown,
		MediaAttachment: bytes.NewReader(art),
	}
	if _, err := bot.EditMessageMedia(ctx, &tgbot.EditMessageMediaParams{
		ChatID:      chatID,
		MessageID:   s.msgID,
		Media:       photo,
		ReplyMarkup: kb,
	}); err != nil {
		m.log.Warn("music refresh: editMessageMedia failed",
			"chat_id", chatID, "err", err)
		return false
	}
	s.trackID = np.TrackID
	return true
}
