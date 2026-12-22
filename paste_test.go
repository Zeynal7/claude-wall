package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestNeedsPaste(t *testing.T) {
	cases := []struct {
		name string
		data string
		want bool
	}{
		{"key", "a", false},
		{"enter", "\r", false},
		{"ctrl-c", "\x03", false},
		{"arrow", "\x1b[A", false},
		{"at threshold", strings.Repeat("x", pasteThreshold), false},
		{"over threshold", strings.Repeat("x", pasteThreshold+1), true},
		{"too long for send-keys", strings.Repeat("line\n", 2000), true},
		{"long with enter", strings.Repeat("x", pasteThreshold) + "\r", true},
		{"long backspace run", strings.Repeat("\x7f", pasteThreshold+1), false},
		{"long with ctrl-c", strings.Repeat("x", pasteThreshold) + "\x03", false},
	}
	for _, c := range cases {
		if got := needsPaste(c.data); got != c.want {
			t.Errorf("%s: needsPaste = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestSendKeysHexArgs(t *testing.T) {
	got := sendKeysHexArgs("Agent:1.2", "a\r\x1b")
	want := []string{"send-keys", "-t", "Agent:1.2", "-H", "61", "0d", "1b"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("sendKeysHexArgs = %q, want %q", got, want)
	}
}

func TestPasteSteps(t *testing.T) {
	got := pasteSteps("Agent:1.2", "wall-paste-7-1")
	want := [][]string{
		{"copy-mode", "-q", "-t", "Agent:1.2"},
		{"load-buffer", "-b", "wall-paste-7-1", "-"},
		{"paste-buffer", "-p", "-r", "-d", "-b", "wall-paste-7-1", "-t", "Agent:1.2"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("pasteSteps = %q, want %q", got, want)
	}
}

// privateTmux starts a tmux server on its own socket running command in
// session "t", and kills it and removes its socket when the test ends. The
// owner's server is never touched.
func privateTmux(t *testing.T, command string) []string {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not installed")
	}
	t.Setenv("TMUX", "")
	server := []string{"-L", fmt.Sprintf("wall-paste-test-%d-%d", os.Getpid(), time.Now().UnixNano()), "-f", "/dev/null"}
	tmux := func(args ...string) *exec.Cmd {
		return exec.Command("tmux", append(append([]string{}, server...), args...)...)
	}
	if out, err := tmux("new-session", "-d", "-s", "t", "-x", "200", "-y", "50", command).CombinedOutput(); err != nil {
		t.Fatalf("new-session: %v: %s", err, out)
	}
	socket, _ := tmux("display-message", "-p", "#{socket_path}").Output()
	t.Cleanup(func() {
		tmux("kill-server").Run()
		if s := strings.TrimSpace(string(socket)); s != "" {
			os.Remove(s)
		}
	})
	return server
}

// waitForFile waits until path holds n bytes, and returns what it holds.
func waitForFile(t *testing.T, path string, n int) string {
	deadline := time.Now().Add(10 * time.Second)
	for {
		b, _ := os.ReadFile(path)
		if len(b) >= n || time.Now().After(deadline) {
			return string(b)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// pasteText is 20000 bytes of short lines: a cooked tty drops input past
// MAX_CANON (1024 on macOS) in one line.
func pasteText() string {
	var b strings.Builder
	for i := 0; b.Len() < 20000; i++ {
		fmt.Fprintf(&b, "line %05d café %s\n", i, strings.Repeat("x", 60))
	}
	return b.String()
}

func TestPasteViaRealTmux(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	server := privateTmux(t, fmt.Sprintf("cat > '%s'", out))
	text := pasteText()

	// a pane left in copy mode still gets the paste
	if err := exec.Command("tmux", append(server, "copy-mode", "-t", "t")...).Run(); err != nil {
		t.Fatalf("copy-mode: %v", err)
	}
	if err := pasteVia(server, "t", text); err != nil {
		t.Fatalf("pasteVia: %v", err)
	}
	if got := waitForFile(t, out, len(text)); got != text {
		t.Fatalf("pane got %d bytes, want %d", len(got), len(text))
	}
	buffers, _ := exec.Command("tmux", append(server, "list-buffers")...).Output()
	if len(buffers) != 0 {
		t.Fatalf("paste buffer left behind: %s", buffers)
	}
}

// bracketedPane starts a private tmux server whose pane program asks for
// bracketed paste, as Claude Code does, and copies its raw input to out.
func bracketedPane(t *testing.T, dir string) (server []string, out string) {
	out, ready := filepath.Join(dir, "out"), filepath.Join(dir, "ready")
	server = privateTmux(t, fmt.Sprintf(`printf '\033[?2004h'; stty raw -echo; touch '%s'; cat > '%s'`, ready, out))
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if _, err := os.Stat(ready); err == nil {
			return server, out
		}
		if time.Now().After(deadline) {
			t.Fatal("pane program did not start")
		}
	}
}

func TestPasteViaRealTmuxBracketed(t *testing.T) {
	server, out := bracketedPane(t, t.TempDir())
	text := pasteText()
	if err := pasteVia(server, "t", text); err != nil {
		t.Fatalf("pasteVia: %v", err)
	}
	want := "\x1b[200~" + text + "\x1b[201~"
	if got := waitForFile(t, out, len(want)); got != want {
		t.Fatalf("pane got %d bytes, want %d (start %q)", len(got), len(want), got[:min(len(got), 20)])
	}
}

func TestTypeViaRealTmuxEnterAfterPaste(t *testing.T) {
	server, out := bracketedPane(t, t.TempDir())
	text := pasteText()
	if err := typeVia(server, "t", text+"\r"); err != nil {
		t.Fatalf("typeVia: %v", err)
	}
	want := "\x1b[200~" + text + "\x1b[201~\r"
	if got := waitForFile(t, out, len(want)); got != want {
		t.Fatalf("pane got %d bytes, want %d (end %q)", len(got), len(want), got[max(0, len(got)-20):])
	}
}
