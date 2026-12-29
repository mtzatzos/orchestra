// Package rex implements the runtime with the rex command-line tool.
//
// The package hides the sessions that hold the blocks: it finds or creates a
// session when necessary, also after a restart of the Rex server.
package rex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/mtzatzos/orchestra/internal/domain"
	"github.com/mtzatzos/orchestra/internal/runtime"
)

// exitNotFound is the exit status of rex when a session or a block is gone.
const exitNotFound = 3

var errNotFound = errors.New("not found")

// submitDelay lets the program read the text before Enter arrives.
const submitDelay = 300 * time.Millisecond

// Rex drives the sessions of orc on the Rex server.
type Rex struct {
	bin     string
	session string // if it is not empty, it replaces the session of each tab
	timeout time.Duration
}

var _ runtime.Runtime = (*Rex)(nil)

// New makes a runtime. If session is not empty, all the new tabs go in the
// session with this label, and not in the session that each tab names.
func New(bin, session string, timeout time.Duration) *Rex {
	return &Rex{bin: bin, session: session, timeout: timeout}
}

// Ping implements runtime.Runtime.
func (r *Rex) Ping(ctx context.Context) error {
	_, err := r.sessions(ctx)
	return err
}

// Start implements runtime.Runtime.
func (r *Rex) Start(ctx context.Context, spec runtime.StartSpec) (domain.BlockRef, error) {
	args := []string{"--label", spec.Label, "-c", spec.Cwd, "--focus=false", "--keep-open", "--json", "--"}
	block, err := r.place(ctx, spec.Tab, append(args, spec.Argv...))
	if err != nil {
		// The command can fail after Rex made the block, for example on a timeout.
		if b, findErr := r.Find(ctx, spec.Tab, spec.Label); findErr == nil && b != nil {
			return *b, nil
		}
		return domain.BlockRef{}, err
	}
	return block, nil
}

// place makes the block next to a block of the tab, or in a new tab.
func (r *Rex) place(ctx context.Context, tab runtime.Tab, args []string) (domain.BlockRef, error) {
	var out struct {
		WindowID string   `json:"window_id"`
		BlockIDs []string `json:"block_ids"`
	}
	beside, err := r.firstExisting(ctx, tab.Blocks)
	if err != nil {
		return domain.BlockRef{}, err
	}
	var session, shell string
	if beside != nil {
		session = beside.SessionID
		args = append([]string{"split", "-s", session, "-b", beside.BlockID, "--split", "right"}, args...)
	} else {
		if session, shell, err = r.ensureSession(ctx, tab); err != nil {
			return domain.BlockRef{}, err
		}
		args = append([]string{"run", "-s", session}, args...)
	}
	if err := r.runJSON(ctx, &out, args...); err != nil {
		return domain.BlockRef{}, err
	}
	if beside != nil {
		out.WindowID = beside.WindowID // rex split does not report it
	}
	if len(out.BlockIDs) == 0 || out.WindowID == "" {
		return domain.BlockRef{}, fmt.Errorf("rex %s: the output has no block ID or window ID", args[0])
	}
	// The look of the tab is not important enough to stop an agent.
	if beside != nil {
		err = r.tile(ctx, session, out.WindowID)
	} else if tab.Title != "" {
		_, err = r.run(ctx, "", "window", "rename", "-s", session, out.WindowID, windowLabel(tab.Title))
	}
	if shell != "" {
		// Rex puts a shell in a new session. The tab of the task replaces it.
		err = errors.Join(err, r.Close(ctx, domain.BlockRef{SessionID: session, BlockID: shell}))
	}
	if err != nil {
		slog.Warn("cannot arrange a tab", "window", out.WindowID, "error", err)
	}
	return domain.BlockRef{SessionID: session, WindowID: out.WindowID, BlockID: out.BlockIDs[0]}, nil
}

// firstExisting returns the first block that still exists, with the window that
// contains it now.
func (r *Rex) firstExisting(ctx context.Context, candidates []domain.BlockRef) (*domain.BlockRef, error) {
	known := map[string][]listedBlock{}
	for _, c := range candidates {
		if _, ok := known[c.SessionID]; !ok {
			blocks, err := r.blocks(ctx, c.SessionID)
			if err != nil {
				return nil, err
			}
			known[c.SessionID] = blocks
		}
		for _, b := range known[c.SessionID] {
			if b.BlockID == c.BlockID && b.WindowID != "" {
				return &domain.BlockRef{SessionID: c.SessionID, WindowID: b.WindowID, BlockID: b.BlockID}, nil
			}
		}
	}
	return nil, nil
}

// windowLabel obeys the limits of Rex: 128 characters and no control characters.
func windowLabel(title string) string {
	label := []rune(strings.Join(strings.Fields(clean(title)), " "))
	if len(label) > 120 {
		label = append(label[:119], '…')
	}
	return string(label)
}

// pane is a node in the layout of a window: a block or a split.
type pane struct {
	BlockID string `json:"block_id"`
	Split   *struct {
		Direction string `json:"direction"`
		Before    pane   `json:"before"`
		After     pane   `json:"after"`
	} `json:"split"`
}

// border is a split between two groups of panes.
type border struct {
	before, after string
	ratio         float64
}

// borders gives the ratios that make all the panes side by side equally wide.
// It returns nil if a pane is above a different one, because then the user
// arranged the tab.
func (p pane) borders() (panes []string, out []border) {
	if p.Split == nil {
		return []string{p.BlockID}, nil
	}
	if p.Split.Direction != "horizontal" {
		return nil, nil
	}
	left, leftBorders := p.Split.Before.borders()
	right, rightBorders := p.Split.After.borders()
	if left == nil || right == nil {
		return nil, nil
	}
	panes = append(left, right...)
	out = append([]border{{before: left[len(left)-1], after: right[0], ratio: float64(len(left)) / float64(len(panes))}}, leftBorders...)
	return panes, append(out, rightBorders...)
}

func (r *Rex) tile(ctx context.Context, session, window string) error {
	var out struct {
		Windows []struct {
			WindowID string `json:"window_id"`
			Layers   []struct {
				Kind   string `json:"kind"`
				Layout pane   `json:"layout"`
			} `json:"layers"`
		} `json:"windows"`
	}
	if err := r.runJSON(ctx, &out, "window", "ls", "-s", session, "--json"); err != nil {
		return err
	}
	for _, w := range out.Windows {
		for _, layer := range w.Layers {
			if w.WindowID != window || layer.Kind != "tiled" {
				continue
			}
			_, borders := layer.Layout.borders()
			for _, b := range borders {
				args, err := json.Marshal(map[string]any{"session_id": session, "direction": "horizontal",
					"before_block_id": b.before, "after_block_id": b.after, "ratio": b.ratio})
				if err != nil {
					return err
				}
				if _, err := r.run(ctx, "", "api", "call", "session.resize_pane", string(args)); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// Find implements runtime.Runtime.
func (r *Rex) Find(ctx context.Context, tab runtime.Tab, label string) (*domain.BlockRef, error) {
	session, err := r.findSession(ctx, tab)
	if err != nil {
		return nil, err
	}
	places := []string{}
	if session != "" {
		places = append(places, session)
	}
	for _, b := range tab.Blocks {
		if !slices.Contains(places, b.SessionID) {
			places = append(places, b.SessionID)
		}
	}
	for _, session := range places {
		blocks, err := r.blocks(ctx, session)
		if err != nil {
			return nil, err
		}
		for _, b := range blocks {
			if b.Label == label {
				return &domain.BlockRef{SessionID: session, WindowID: b.WindowID, BlockID: b.BlockID}, nil
			}
		}
	}
	return nil, nil
}

type listedBlock struct {
	BlockID  string `json:"block_id"`
	WindowID string `json:"window_id"`
	Label    string `json:"label"`
}

// blocks lists the blocks of a session. A session that is gone has none.
func (r *Rex) blocks(ctx context.Context, session string) ([]listedBlock, error) {
	var out struct {
		Blocks []listedBlock `json:"blocks"`
	}
	err := r.runJSON(ctx, &out, "block", "ls", "-s", session, "--json")
	if errors.Is(err, errNotFound) {
		return nil, nil
	}
	return out.Blocks, err
}

// Status implements runtime.Runtime.
func (r *Rex) Status(ctx context.Context, b domain.BlockRef) (runtime.Status, error) {
	var process struct {
		LastExit *struct{} `json:"last_exit"`
	}
	err := r.runJSON(ctx, &process, "block", "call", "-s", b.SessionID, "-b", b.BlockID, "process")
	if errors.Is(err, errNotFound) || (err == nil && process.LastExit != nil) {
		return runtime.Status{}, nil
	}
	if err != nil {
		return runtime.Status{}, err
	}
	var status struct {
		Records []record `json:"records"`
	}
	err = r.runJSON(ctx, &status, "block", "call", "-s", b.SessionID, "-b", b.BlockID, "program_status")
	if errors.Is(err, errNotFound) {
		return runtime.Status{}, nil
	}
	if err != nil {
		return runtime.Status{}, err
	}
	out := runtime.Status{Alive: true}
	for _, rec := range status.Records {
		if s := rec.signal(b.BlockID); s != nil {
			out.Signal = s
		}
	}
	return out, nil
}

// Say implements runtime.Runtime.
func (r *Rex) Say(ctx context.Context, b domain.BlockRef, text string) error {
	if _, err := r.run(ctx, clean(text), "send", "-s", b.SessionID, "-b", b.BlockID); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(submitDelay):
	}
	return r.Press(ctx, b, "enter")
}

// clean removes the characters that a terminal program reads as key presses.
func clean(text string) string {
	text = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\t", "    ").Replace(strings.TrimSpace(text))
	return strings.Map(func(c rune) rune {
		if c != '\n' && unicode.IsControl(c) {
			return -1
		}
		return c
	}, text)
}

// Press implements runtime.Runtime.
func (r *Rex) Press(ctx context.Context, b domain.BlockRef, keys ...string) error {
	_, err := r.run(ctx, "", append([]string{"send-key", "-s", b.SessionID, "-b", b.BlockID}, keys...)...)
	return err
}

// Capture implements runtime.Runtime.
func (r *Rex) Capture(ctx context.Context, b domain.BlockRef, format string) (string, error) {
	out, err := r.run(ctx, "", "capture", "-s", b.SessionID, "-b", b.BlockID, "--trim", "--format", format)
	if errors.Is(err, errNotFound) {
		return "", domain.Errorf(domain.NotFound, "the terminal of this run is closed")
	}
	return string(out), err
}

// Close implements runtime.Runtime.
func (r *Rex) Close(ctx context.Context, b domain.BlockRef) error {
	_, err := r.run(ctx, "", "block", "close", b.BlockID, "-s", b.SessionID)
	if errors.Is(err, errNotFound) {
		return nil
	}
	return err
}

// Signals implements runtime.Runtime.
func (r *Rex) Signals(ctx context.Context) <-chan domain.Signal {
	out := make(chan domain.Signal)
	go func() {
		defer close(out)
		const minDelay, maxDelay = time.Second, 10 * time.Second
		delay := minDelay
		for {
			started := time.Now()
			err := r.follow(ctx, out)
			if ctx.Err() != nil {
				return
			}
			slog.Debug("rex event stream ended", "error", err)
			delay = min(delay*2, maxDelay)
			if time.Since(started) > maxDelay {
				delay = minDelay
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
		}
	}()
	return out
}

// follow sends the signals of one event stream until the stream ends. The
// stream covers all the sessions of the server, also the new ones.
func (r *Rex) follow(ctx context.Context, out chan<- domain.Signal) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.bin, "events", "--all", "--json")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	defer cmd.Wait()
	defer cancel()
	lines := bufio.NewReader(stdout)
	for {
		line, err := lines.ReadBytes('\n')
		if err != nil {
			return err
		}
		signal := parseEvent(line, time.Now())
		if signal == nil {
			continue
		}
		select {
		case out <- *signal:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// parseEvent translates one line of rex events. Events without a meaning for
// orc give nil.
func parseEvent(line []byte, now time.Time) *domain.Signal {
	var e struct {
		Payload struct {
			Event struct {
				Type    string `json:"type"`
				Payload struct {
					BlockID string `json:"block_id"`
					Name    string `json:"name"`
					Payload struct {
						Record *record `json:"record"`
					} `json:"payload"`
				} `json:"payload"`
			} `json:"event"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(line, &e); err != nil {
		slog.Warn("cannot read a rex event", "error", err)
		return nil
	}
	event := e.Payload.Event
	block := event.Payload
	switch {
	case event.Type == "block_closed", event.Type == "block_event" && block.Name == "child_exited":
		return &domain.Signal{BlockID: block.BlockID, Kind: domain.SignalExited, At: now}
	case event.Type == "block_event" && block.Name == "program_status_changed" && block.Payload.Record != nil:
		return block.Payload.Record.signal(block.BlockID)
	}
	return nil
}

// record is a status record of the Rex Program Status Protocol.
type record struct {
	ID        string    `json:"id"`
	State     string    `json:"state"`
	Kind      string    `json:"kind"`
	Msg       string    `json:"msg"`
	UpdatedAt time.Time `json:"updated_at"`
}

// signal translates a record. A record with an ID is about a part of the
// program, not about the program, and gives nil.
func (r record) signal(blockID string) *domain.Signal {
	if r.ID != "" {
		return nil
	}
	s := &domain.Signal{BlockID: blockID, Detail: r.Msg, At: r.UpdatedAt.UTC()}
	switch r.State {
	case "working":
		s.Kind = domain.SignalTurnStarted
	case "blocked":
		s.Kind, s.Input = domain.SignalNeedsInput, domain.InputQuestion
		if r.Kind == "permission" || r.Kind == "auth" {
			s.Input = domain.InputPermission
		}
	case "done", "error":
		s.Kind = domain.SignalTurnEnded
	default:
		s.Kind = domain.SignalIdle
	}
	return s
}

type listedSession struct {
	SessionID string `json:"session_id"`
	Label     string `json:"label"`
}

func (r *Rex) sessions(ctx context.Context) ([]listedSession, error) {
	var out struct {
		Sessions []listedSession `json:"sessions"`
	}
	err := r.runJSON(ctx, &out, "ls", "--json")
	return out.Sessions, err
}

// sessionLabel gives the name of the session for a new tab.
func (r *Rex) sessionLabel(tab runtime.Tab) string {
	name := r.session
	if name == "" {
		name = tab.Session
	}
	// Rex would read a name with "-" at the start as an option.
	if name = strings.TrimLeft(windowLabel(name), "- "); name == "" {
		return "orchestra"
	}
	return name
}

// findSession returns the ID of the session for a new tab, or an empty string if
// there is none. A label with the same capital letters is preferred.
func (r *Rex) findSession(ctx context.Context, tab runtime.Tab) (id string, err error) {
	sessions, err := r.sessions(ctx)
	if err != nil {
		return "", err
	}
	label := r.sessionLabel(tab)
	for _, s := range sessions {
		if s.Label == label {
			return s.SessionID, nil
		}
		if id == "" && strings.EqualFold(s.Label, label) {
			id = s.SessionID
		}
	}
	return id, nil
}

// ensureSession finds or makes the session for a new tab. If the session is
// new, shell is the block that Rex put in it.
func (r *Rex) ensureSession(ctx context.Context, tab runtime.Tab) (id, shell string, err error) {
	if id, err = r.findSession(ctx, tab); err != nil || id != "" {
		return id, "", err
	}
	var out struct {
		SessionID string `json:"session_id"`
		Windows   []struct {
			BlockIDs []string `json:"block_ids"`
		} `json:"initial_windows"`
	}
	if err := r.runJSON(ctx, &out, "new", r.sessionLabel(tab), "--json"); err != nil {
		return "", "", err
	}
	if out.SessionID == "" {
		return "", "", errors.New("rex new: the output has no session ID")
	}
	if len(out.Windows) == 1 && len(out.Windows[0].BlockIDs) == 1 {
		shell = out.Windows[0].BlockIDs[0]
	}
	return out.SessionID, shell, nil
}

func (r *Rex) runJSON(ctx context.Context, into any, args ...string) error {
	out, err := r.run(ctx, "", args...)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(out, into); err != nil {
		return fmt.Errorf("rex %s: cannot read the output: %w", args[0], err)
	}
	return nil
}

func (r *Rex) run(ctx context.Context, stdin string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.bin, args...)
	cmd.Stdin = strings.NewReader(stdin)
	cmd.WaitDelay = time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if err == nil {
		return stdout.Bytes(), nil
	}
	if ctx.Err() != nil {
		return nil, fmt.Errorf("rex %s: %w", args[0], ctx.Err())
	}
	msg := strings.TrimSpace(strings.TrimPrefix(stderr.String(), "Error: "))
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == exitNotFound {
		return nil, fmt.Errorf("rex %s: %s: %w", args[0], msg, errNotFound)
	}
	if msg == "" {
		msg = err.Error()
	}
	return nil, fmt.Errorf("rex %s: %s", args[0], msg)
}
