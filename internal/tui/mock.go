package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/ojas/musicli/internal/player"
	"github.com/ojas/musicli/internal/ytmusic"
)

// Mock backend tuning. These are the only knobs the demo needs: how often the
// fake playhead advances, how deep the event queue is, and how much data the
// fixture library holds.
const (
	mockTickInterval = 300 * time.Millisecond
	mockEventBuffer  = 32
	mockVolumePct    = 70
	mockSongCount    = 12
	// mockSearchLimit bounds fake search results the way the real client's
	// SearchOptions.Limit does, so the TUI sees identical shapes.
	mockSearchLimit = 20
)

// errQueueEmpty is the mock queue's rejection of moves on an empty queue.
var errQueueEmpty = errors.New("queue is empty")

// mockSongSpec is one fake track in the demo library. The set is deliberately
// varied (two CJK titles, durations from 1:35 to 6:52) so truncation, the
// duration column, and east-asian width all get exercised by `go run`.
type mockSongSpec struct {
	title, artist, album string
	secs                 int
}

// mockSongSpecs backs all12 demo tracks; index order is stable because the
// mock queue and the Songs panel both derive from it.
var mockSongSpecs = []mockSongSpec{
	{"Midnight Signal", "Neon Harbor", "Afterglow", 222},
	{"Paper Planes", "The Foxgloves", "Kitchen Table", 187},
	{"晴天", "周杰伦", "叶惠美", 269},
	{"Slow Elevator", "Marguerite", "Lobby Music", 301},
	{"Analog Heart", "Vera Lin", "Static Bloom", 245},
	{"Harbor Lights", "Neon Harbor", "Afterglow", 198},
	{"Cold Coffee", "The Foxgloves", "Kitchen Table", 176},
	{"Paper Moon Waltz", "Ivory Coast Quartet", "Nocturnes", 412},
	{"Static Bloom", "Vera Lin", "Static Bloom", 233},
	{"Lobby Music", "Marguerite", "Lobby Music", 165},
	{"Afterglow (Reprise)", "Neon Harbor", "Afterglow", 95},
	{"月亮代表我的心", "邓丽君", "淡淡幽情", 191},
}

// mockAlbumSpecs gives the search mode something to find under the Albums
// filter; without them the tab cycle would look broken in the demo.
var mockAlbumSpecs = []mockSongSpec{
	{"Afterglow", "Neon Harbor", "", 0},
	{"Kitchen Table", "The Foxgloves", "", 0},
	{"叶惠美", "周杰伦", "", 0},
	{"Nocturnes", "Ivory Coast Quartet", "", 0},
}

// mockSongItems converts the fixtures into the Item shape the TUI consumes.
func mockSongItems(specs []mockSongSpec, kind string) []ytmusic.Item {
	items := make([]ytmusic.Item, 0, len(specs))
	for i, s := range specs {
		items = append(items, ytmusic.Item{
			Type:        kind,
			ID:          fmt.Sprintf("MOCK%s%02d", strings.ToUpper(kind), i+1),
			VideoID:     fmt.Sprintf("MOCK%s%02d", strings.ToUpper(kind), i+1),
			Name:        s.title,
			Artists:     []string{s.artist},
			Album:       s.album,
			DurationSec: s.secs,
		})
	}
	return items
}

// mockPlaylist couples a playlist header with its tracks so the mock can
// answer LibraryPlaylists (headers only) and Playlist (header + tracks).
type mockPlaylist struct {
	header ytmusic.Item
	tracks []ytmusic.Item
}

// mockLibrary is the offline Library: a fixed fixture library, a substring
// search over it, and a ratings log so `L` can be asserted in tests.
type mockLibrary struct {
	mu        sync.Mutex
	songs     []ytmusic.Item
	albums    []ytmusic.Item
	playlists []mockPlaylist
	ratings   map[string]string
}

func newMockLibrary() *mockLibrary {
	songs := mockSongItems(mockSongSpecs, "song")
	albums := mockSongItems(mockAlbumSpecs, "album")

	mkPlaylist := func(id, name string, idx []int) mockPlaylist {
		tracks := make([]ytmusic.Item, 0, len(idx))
		for _, i := range idx {
			tracks = append(tracks, songs[i])
		}
		return mockPlaylist{
			header: ytmusic.Item{
				Type:       "playlist",
				ID:         id,
				PlaylistID: id,
				Name:       name,
				Count:      fmt.Sprintf("%d songs", len(tracks)),
			},
			tracks: tracks,
		}
	}
	liked := make([]int, 0, mockSongCount/2)
	supermix := make([]int, 0, mockSongCount-mockSongCount/2)
	for i := 0; i < mockSongCount; i++ {
		if i%2 == 0 {
			liked = append(liked, i)
		} else {
			supermix = append(supermix, i)
		}
	}
	return &mockLibrary{
		songs:  songs,
		albums: albums,
		playlists: []mockPlaylist{
			mkPlaylist("MOCKPLLIKED", "Liked Music", liked),
			mkPlaylist("MOCKPLSUPER", "My Supermix", supermix),
		},
		ratings: map[string]string{},
	}
}

// Search matches the query as a case-insensitive substring of the item name
// or its artists, restricted to opts.Kind — the same surface the real client
// exposes, minus the network.
func (l *mockLibrary) Search(_ context.Context, query string, opts ytmusic.SearchOptions) (ytmusic.SearchResult, error) {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return ytmusic.SearchResult{}, errors.New("query required")
	}
	kind := opts.Kind
	if kind == "" {
		kind = "all"
	}
	var pool []ytmusic.Item
	switch kind {
	case "song":
		pool = l.songs
	case "album":
		pool = l.albums
	case "playlist":
		for _, p := range l.playlists {
			pool = append(pool, p.header)
		}
	default:
		pool = append(append([]ytmusic.Item{}, l.songs...), l.albums...)
		for _, p := range l.playlists {
			pool = append(pool, p.header)
		}
	}
	items := []ytmusic.Item{}
	for _, it := range pool {
		hay := strings.ToLower(appendNonEmpty(it.Name, it.Artists...))
		if strings.Contains(hay, q) {
			items = append(items, it)
		}
	}
	total := len(items)
	if opts.Limit > 0 && len(items) > opts.Limit {
		items = items[:opts.Limit]
	}
	return ytmusic.SearchResult{Type: kind, Query: query, Total: total, Items: items}, nil
}

// Playlist returns the header plus its tracks, honouring limit like the real
// continuation-paging client does.
func (l *mockLibrary) Playlist(_ context.Context, playlistID string, limit int) (ytmusic.Item, []ytmusic.Item, error) {
	for _, p := range l.playlists {
		if p.header.ID == playlistID || p.header.PlaylistID == playlistID {
			tracks := p.tracks
			if limit > 0 && len(tracks) > limit {
				tracks = tracks[:limit]
			}
			return p.header, tracks, nil
		}
	}
	return ytmusic.Item{}, nil, fmt.Errorf("playlist %q not found", playlistID)
}

// LibraryPlaylists returns only the playlist headers, as the browse endpoint
// does.
func (l *mockLibrary) LibraryPlaylists(_ context.Context, limit int, _ string) ([]ytmusic.Item, error) {
	headers := make([]ytmusic.Item, 0, len(l.playlists))
	for _, p := range l.playlists {
		headers = append(headers, p.header)
	}
	if limit > 0 && len(headers) > limit {
		headers = headers[:limit]
	}
	return headers, nil
}

// LibrarySongs seeds the Songs panel at startup, mirroring `ytm-cli playlist`
// style browsing of the liked-songs shelf.
func (l *mockLibrary) LibrarySongs(_ context.Context, limit int, _ string) ([]ytmusic.Item, error) {
	songs := l.songs
	if limit > 0 && len(songs) > limit {
		songs = songs[:limit]
	}
	return songs, nil
}

// Rate records the like so tests (and the demo's toast) can observe it.
func (l *mockLibrary) Rate(_ context.Context, videoID, rating string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ratings[videoID] = rating
	return nil
}

// Rating exposes the last rating for a video; used by tests only.
func (l *mockLibrary) Rating(videoID string) (string, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	r, ok := l.ratings[videoID]
	return r, ok
}

// appendNonEmpty joins the head with the tails using " · ", skipping empties —
// the same label composition the Now Playing panel uses.
func appendNonEmpty(head string, tails ...string) string {
	parts := []string{}
	if head != "" {
		parts = append(parts, head)
	}
	for _, t := range tails {
		if t != "" {
			parts = append(parts, t)
		}
	}
	return strings.Join(parts, " · ")
}

// mockPlayback is a ticker-driven Player: it advances the playhead in its own
// goroutine and pushes events on a buffered channel, exactly like mpv's reader
// goroutine does. Nothing here runs on the Bubble Tea update loop.
type mockPlayback struct {
	mu     sync.Mutex
	snap   player.Snapshot
	events chan player.Event
	stop   chan struct{}
	once   sync.Once // Events() may be called repeatedly; the ticker starts once
	closed sync.Once
}

// newMockPlayback starts with track 0 already playing so the demo opens on a
// live progress bar instead of an empty panel.
func newMockPlayback() *mockPlayback {
	seed := itemToTrack(mockSongItems(mockSongSpecs, "song")[0])
	return &mockPlayback{
		snap: player.Snapshot{
			State:    player.StatePlaying,
			Track:    seed,
			Position: 0,
			Volume:   mockVolumePct,
		},
		events: make(chan player.Event, mockEventBuffer),
		stop:   make(chan struct{}),
	}
}

// Load swaps the track and reports it as loaded; position resets to zero.
func (p *mockPlayback) Load(_ context.Context, t player.Track) error {
	p.mu.Lock()
	p.snap.Track = t
	p.snap.Position = 0
	p.snap.State = player.StatePlaying
	p.mu.Unlock()
	p.emit(player.Event{Kind: player.EventFileLoaded})
	return nil
}

// Toggle flips between playing and paused, mirroring mpv's pause property.
func (p *mockPlayback) Toggle() error {
	p.mu.Lock()
	if p.snap.State == player.StatePlaying {
		p.snap.State = player.StatePaused
	} else {
		p.snap.State = player.StatePlaying
	}
	paused := p.snap.State != player.StatePlaying
	p.mu.Unlock()
	p.emit(player.Event{Kind: player.EventPause, Paused: paused})
	return nil
}

// SeekBy moves the playhead, clamped to [0, duration] like mpv does.
func (p *mockPlayback) SeekBy(delta float64) error {
	p.mu.Lock()
	p.snap.Position = clampFloat(p.snap.Position+delta, 0, trackDuration(p.snap.Track))
	p.mu.Unlock()
	p.emit(player.Event{Kind: player.EventTimePos})
	return nil
}

// SetVolume clamps to 0-100 and emits TimePos purely to trigger a snapshot
// refresh: player.Event has no volume kind, and the TUI re-reads Snapshot on
// every event.
func (p *mockPlayback) SetVolume(pct int) error {
	p.mu.Lock()
	p.snap.Volume = clampInt(pct, 0, 100)
	p.mu.Unlock()
	p.emit(player.Event{Kind: player.EventTimePos})
	return nil
}

// Snapshot returns a copy: callers render from it without sharing state with
// the ticker goroutine.
func (p *mockPlayback) Snapshot() player.Snapshot {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.snap
}

// Events lazily starts the ticker on first subscription so tests that never
// run Init do not leak a goroutine.
func (p *mockPlayback) Events() <-chan player.Event {
	p.once.Do(func() { p.start() })
	return p.events
}

func (p *mockPlayback) start() {
	go func() {
		ticker := time.NewTicker(mockTickInterval)
		defer ticker.Stop()
		for {
			select {
			case <-p.stop:
				return
			case <-ticker.C:
				p.mu.Lock()
				playing := p.snap.State == player.StatePlaying
				if playing {
					p.snap.Position += mockTickInterval.Seconds()
					if d := trackDuration(p.snap.Track); d > 0 && p.snap.Position > d {
						// Hold at the end: auto-advance is Track C's job, and
						// the demo should not silently skip tracks.
						p.snap.Position = d
					}
				}
				p.mu.Unlock()
				if playing {
					p.emit(player.Event{Kind: player.EventTimePos})
				}
			}
		}
	}()
}

// close stops the ticker. Run and the tests defer it so no goroutine outlives
// the program.
func (p *mockPlayback) close() {
	p.closed.Do(func() { close(p.stop) })
}

// emit never blocks: a slow UI must not stall the backend, so overflow drops
// the oldest frame instead of back-pressuring mpv's reader (same policy the
// real backend needs).
func (p *mockPlayback) emit(ev player.Event) {
	select {
	case p.events <- ev:
	default:
		select {
		case <-p.events:
		default:
		}
		select {
		case p.events <- ev:
		default:
		}
	}
}

// mockQueue is the app-owned queue: pure state, no playback side effects. The
// TUI loads tracks through Loader, which is the contract documented on
// QueueEditor in deps.go.
type mockQueue struct {
	mu      sync.Mutex
	tracks  []player.Track
	cur     int
	shuffle bool
	repeat  string
}

func newMockQueue() *mockQueue {
	return &mockQueue{
		tracks: itemsToTracks(mockSongItems(mockSongSpecs, "song")),
		cur:    0,
		repeat: "off",
	}
}

func (q *mockQueue) Snapshot() []player.Track {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.tracks) == 0 {
		return nil
	}
	return append([]player.Track{}, q.tracks...)
}

func (q *mockQueue) CurrentIndex() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.cur
}

func (q *mockQueue) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.tracks)
}

func (q *mockQueue) Enqueue(tracks ...player.Track) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.tracks = append(q.tracks, tracks...)
	return nil
}

// PlayNext inserts directly after the cursor so `A` plays next, not last.
func (q *mockQueue) PlayNext(track player.Track) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.tracks) == 0 {
		q.tracks = []player.Track{track}
		q.cur = 0
		return nil
	}
	at := q.cur + 1
	q.tracks = append(q.tracks[:at], append([]player.Track{track}, q.tracks[at:]...)...)
	return nil
}

// Remove splices the index out and keeps the cursor pointing at a live row.
func (q *mockQueue) Remove(index int) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if index < 0 || index >= len(q.tracks) {
		return fmt.Errorf("queue index %d out of range", index)
	}
	q.tracks = append(q.tracks[:index], q.tracks[index+1:]...)
	switch {
	case len(q.tracks) == 0:
		q.cur = 0
	case index < q.cur:
		q.cur--
	case q.cur >= len(q.tracks):
		q.cur = len(q.tracks) - 1
	}
	return nil
}

// Next wraps only when repeat is on, so `n` at the end of the queue stops
// rather than surprising the user.
func (q *mockQueue) Next() error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.tracks) == 0 {
		return errQueueEmpty
	}
	switch q.repeat {
	case "one":
		return nil
	case "all":
		q.cur = (q.cur + 1) % len(q.tracks)
	default:
		if q.cur < len(q.tracks)-1 {
			q.cur++
		}
	}
	return nil
}

func (q *mockQueue) Prev() error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if len(q.tracks) == 0 {
		return errQueueEmpty
	}
	if q.cur > 0 {
		q.cur--
	} else if q.repeat == "all" {
		q.cur = len(q.tracks) - 1
	}
	return nil
}

// SetContext is the "enter replaces queue with list context" behaviour: it
// swaps the whole queue and parks the cursor on the chosen track.
func (q *mockQueue) SetContext(tracks []player.Track, index int) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.tracks = append([]player.Track{}, tracks...)
	if len(q.tracks) == 0 {
		q.cur = 0
		return nil
	}
	q.cur = clampInt(index, 0, len(q.tracks)-1)
	return nil
}

func (q *mockQueue) PlayAt(index int) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	if index < 0 || index >= len(q.tracks) {
		return fmt.Errorf("queue index %d out of range", index)
	}
	q.cur = index
	return nil
}

func (q *mockQueue) Shuffle() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.shuffle
}

func (q *mockQueue) Repeat() string {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.repeat
}

func (q *mockQueue) ToggleShuffle() error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.shuffle = !q.shuffle
	return nil
}

// CycleRepeat walks off → all → one → off, the order the plan documents.
func (q *mockQueue) CycleRepeat() error {
	q.mu.Lock()
	defer q.mu.Unlock()
	switch q.repeat {
	case "off":
		q.repeat = "all"
	case "all":
		q.repeat = "one"
	default:
		q.repeat = "off"
	}
	return nil
}

// NewMockDeps returns fully populated backends so Run (and the tests) get an
// interactive demo with no network, no mpv and no login. The returned function
// stops the playback ticker; callers must defer it.
func NewMockDeps() (Deps, func()) {
	pb := newMockPlayback()
	return Deps{
		Library:  newMockLibrary(),
		Playback: pb,
		Queue:    newMockQueue(),
		Now:      time.Now,
	}, pb.close
}

// clampInt clamps v into [lo, hi]. An inverted range (empty list, hi = -1)
// resolves to lo so a cursor never lands on a negative index.
func clampInt(v, lo, hi int) int {
	if hi < lo {
		return lo
	}
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func clampFloat(v, lo, hi float64) float64 {
	if hi > 0 && v > hi {
		return hi
	}
	if v < lo {
		return lo
	}
	return v
}

// trackDuration reports a track's length, treating 0 as "unknown" so the
// progress bar degrades to a bare position instead of dividing by zero.
func trackDuration(t player.Track) float64 {
	return t.DurationS
}
