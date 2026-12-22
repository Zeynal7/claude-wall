package main

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Phone fit. A tmux session that no terminal is attached to has no client to
// size its window, so it keeps the size it was made at: a session launched
// from the phone is 80x24, split so Claude Code gets 10 rows, and the phone
// shows those 10 rows with the rest of the screen empty. While a phone views a
// pane of such a session, the pane gets taller to fill the phone's screen.
// Only rows are added: the width is never changed (a narrower Claude Code
// wraps its status line). The last phone to leave puts the window back as it
// was. A terminal attached on the Mac owns the size while it is in use (a key
// in the last 10 minutes): then a pane stacked with others (Claude Code over
// lazygit) is zoomed to the whole window instead, and unzoomed when the last
// phone leaves, unless someone changed the zoom in the meantime. A terminal
// left idle longer gives way: the window grows for the phone, held at that
// size, and goes back to the terminal when the last phone leaves. What is held
// is saved, so a restart of the wall puts it back too.

// A terminal used this recently owns its window's size.
const terminalInUse = 10 * time.Minute

type fitWindow struct {
	Views  int    `json:"-"`
	W      int    `json:"w"` // window size before the first phone view
	H      int    `json:"h"`
	Layout string `json:"layout"` // pane layout before the first phone view
	Zoomed string `json:"zoomed"` // pane id the phone zoomed, when a terminal is in use
	Held   bool   `json:"held"`   // grown past an idle terminal's size, so kept "manual"
}

var (
	fitMu   sync.Mutex
	fitWins = map[string]*fitWindow{} // by tmux window id (@N)
)

// phoneView is one phone connection's hold on a window.
type phoneView struct {
	wid  string
	once sync.Once
}

// tmuxFields reads tmux formats for target, one per field.
func tmuxFields(target string, formats ...string) []string {
	out, err := tmuxOutput("display-message", "-p", "-t", target, strings.Join(formats, "\t"))
	if err != nil {
		return nil
	}
	f := strings.Split(strings.TrimRight(out, "\n"), "\t")
	if len(f) != len(formats) {
		return nil
	}
	return f
}

// terminalsOn counts the terminals attached to a session: in use, and idle
// past terminalInUse. The hub's own control-mode client is attached too but
// never sizes a window, so it is left out.
func terminalsOn(session string) (inUse, idle int) {
	out, err := tmuxOutput("list-clients", "-t", session, "-F", "#{client_control_mode} #{client_activity}")
	if err != nil {
		return 1, 0 // unsure: leave the window alone
	}
	cutoff := time.Now().Add(-terminalInUse).Unix()
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Fields(l)
		if len(f) != 2 || f[0] != "0" {
			continue
		}
		if int64(atoi(f[1])) >= cutoff {
			inUse++
		} else {
			idle++
		}
	}
	return inUse, idle
}

func atoi(s string) int {
	var n int
	fmt.Sscanf(s, "%d", &n)
	return n
}

// fitPhone makes target at least rows tall for a phone. Pass the connection's
// view from the previous call (nil the first time) and keep the one returned;
// release it when the connection closes.
func fitPhone(view *phoneView, target string, rows int) *phoneView {
	if rows < 5 || rows > 200 {
		return view
	}
	fitMu.Lock()
	defer fitMu.Unlock()
	f := tmuxFields(target, "#{session_id}", "#{window_id}", "#{window_width}",
		"#{window_height}", "#{window_layout}", "#{pane_height}", "#{pane_id}", "#{window_zoomed_flag}", "#{window_panes}")
	if f == nil {
		return view
	}
	wid, ww, wh, ph, pane := f[1], atoi(f[2]), atoi(f[3]), atoi(f[5]), f[6]
	if ph >= rows || ph <= 0 {
		return view // already fills the screen
	}
	inUse, idle := terminalsOn(f[0])
	if st := fitWins[wid]; inUse > 0 || (st != nil && st.Zoomed != "") {
		// Zoom only a pane stacked under or over another: one beside it is
		// already full height, and zooming would only make it wider.
		if ph >= wh {
			return view
		}
		return zoomForPhone(view, target, wid, pane, f[7] == "1", atoi(f[8]))
	}
	if view == nil || view.wid != wid {
		if view != nil {
			releaseLocked(view.wid)
		}
		st := fitWins[wid]
		if st == nil {
			st = &fitWindow{W: ww, H: wh, Layout: f[4], Held: idle > 0}
			fitWins[wid] = st
			saveFitsLocked()
		}
		st.Views++
		view = &phoneView{wid: wid}
		log.Printf("[phonefit] %s %s: %d rows for a phone (%d viewing, was %dx%d, idle terminals %d)", wid, target, rows, st.Views, ww, wh, idle)
	}
	resizeWindow(wid, ww, wh+rows-ph, fitWins[wid].Held)
	if f[7] != "1" {
		tmuxExec("resize-pane", "-t", pane, "-y", fmt.Sprint(rows)) // the new rows go to this pane
	}
	return view
}

// zoomForPhone zooms a split pane of a window a terminal is attached to. A
// window already zoomed, by its owner or by another phone, is left as it is.
func zoomForPhone(view *phoneView, target, wid, pane string, zoomed bool, panes int) *phoneView {
	if view != nil && view.wid == wid {
		return view
	}
	if st := fitWins[wid]; st != nil && st.Zoomed != "" { // another phone zoomed it: hold it open too
		if view != nil {
			releaseLocked(view.wid)
		}
		st.Views++
		return &phoneView{wid: wid}
	}
	if panes < 2 || zoomed || fitWins[wid] != nil {
		return view
	}
	if view != nil {
		releaseLocked(view.wid)
	}
	if tmuxExec("resize-pane", "-Z", "-t", pane) != nil {
		return view
	}
	fitWins[wid] = &fitWindow{Views: 1, Zoomed: pane}
	saveFitsLocked()
	log.Printf("[phonefit] %s %s: zoomed for a phone (a terminal in use owns the size)", wid, target)
	return &phoneView{wid: wid}
}

// resizeWindow sets the window size, then drops the "manual" window-size that
// resize-window leaves behind, so a terminal attaching later still sizes it.
// held keeps it, so an idle terminal attached now does not size it back.
func resizeWindow(wid string, cols, rows int, held bool) {
	tmuxExec("resize-window", "-t", wid, "-x", fmt.Sprint(cols), "-y", fmt.Sprint(rows))
	if !held {
		tmuxExec("set-option", "-w", "-u", "-t", wid, "window-size")
	}
}

func (v *phoneView) release() {
	if v == nil {
		return
	}
	v.once.Do(func() {
		fitMu.Lock()
		defer fitMu.Unlock()
		releaseLocked(v.wid)
	})
}

func releaseLocked(wid string) {
	st := fitWins[wid]
	if st == nil {
		return
	}
	if st.Views--; st.Views > 0 {
		return
	}
	delete(fitWins, wid)
	saveFitsLocked()
	putBack(wid, st)
}

// putBack undoes what phones did to a window: unzoom what was zoomed, or give
// it back its size and layout.
func putBack(wid string, st *fitWindow) {
	if st.Zoomed != "" {
		// Unzoom only what the phone zoomed: still zoomed, on the same pane.
		if f := tmuxFields(wid, "#{window_zoomed_flag}", "#{pane_id}"); f != nil && f[0] == "1" && f[1] == st.Zoomed {
			tmuxExec("resize-pane", "-Z", "-t", st.Zoomed)
			log.Printf("[phonefit] %s: last phone left, unzoomed", wid)
		}
		return
	}
	f := tmuxFields(wid, "#{session_id}")
	if f == nil {
		return // window is gone
	}
	if !st.Held {
		if inUse, idle := terminalsOn(f[0]); inUse+idle > 0 {
			return // a terminal attached since, and sizes it now
		}
	}
	resizeWindow(wid, st.W, st.H, false)
	tmuxExec("select-layout", "-t", wid, st.Layout)
	log.Printf("[phonefit] %s: last phone left, back to %dx%d", wid, st.W, st.H)
}

func fitsFile() string {
	return filepath.Join(os.Getenv("HOME"), ".claude", "claude-wall", "phonefit.json")
}

// saveFitsLocked records the windows phones changed, so restoreFits can put
// them back after a restart that cut the phones off.
func saveFitsLocked() {
	b, err := json.Marshal(fitWins)
	if err == nil {
		err = os.WriteFile(fitsFile(), b, 0644)
	}
	if err != nil {
		log.Printf("[phonefit] saving %s: %v", fitsFile(), err)
	}
}

// restoreFits puts back every window a phone held when the wall last stopped.
func restoreFits() {
	b, err := os.ReadFile(fitsFile())
	if err != nil {
		return
	}
	held := map[string]*fitWindow{}
	if json.Unmarshal(b, &held) == nil {
		for wid, st := range held {
			putBack(wid, st)
		}
	}
	os.Remove(fitsFile())
}
