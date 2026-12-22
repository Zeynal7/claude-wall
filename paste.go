package main

import (
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"time"
)

// pasteThreshold is the size above which input goes to a pane as a paste.
// send-keys -H spells each byte as its own argument, and tmux refuses a
// command over its message limit ("command too long" at about 6 KB of text),
// so a large send-keys never arrives. Keystrokes stay on send-keys below it.
const pasteThreshold = 1024

// pasteSeq numbers paste buffers, so two pastes at once never share one.
var pasteSeq atomic.Uint64

// sendKeysHexArgs returns the tmux arguments that type data into target byte
// for byte, escape sequences and control keys included.
func sendKeysHexArgs(target, data string) []string {
	args := make([]string, 0, len(data)+4)
	args = append(args, "send-keys", "-t", target, "-H")
	for _, b := range []byte(data) {
		args = append(args, fmt.Sprintf("%02x", b))
	}
	return args
}

// needsPaste reports whether data is too long to send as keystrokes. A run
// of backspaces or a Ctrl-C stays keys at any length: pasted, they would
// arrive as characters.
func needsPaste(data string) bool {
	return len(data) > pasteThreshold && !strings.ContainsAny(data, "\x7f\x03")
}

// typeToPane sends data to target as keystrokes, or as a paste when it is
// too long for them (an old cached page sends pastes as input).
func typeToPane(target, data string) error {
	return typeVia(nil, target, data)
}

// typeVia is typeToPane on the tmux server that server selects. A trailing
// Enter is pressed after the paste: inside the paste markers it would be a
// newline, and the prompt would not submit.
func typeVia(server []string, target, data string) error {
	tmux := func(args ...string) *exec.Cmd {
		return exec.Command("tmux", append(append([]string{}, server...), args...)...)
	}
	if !needsPaste(data) {
		return tmux(sendKeysHexArgs(target, data)...).Run()
	}
	text, enter := strings.CutSuffix(data, "\r")
	if err := pasteVia(server, target, text); err != nil || !enter {
		return err
	}
	time.Sleep(150 * time.Millisecond)
	return tmux("send-keys", "-t", target, "Enter").Run()
}

// pasteSteps returns the tmux commands that paste through buffer into target.
//   - copy-mode -q: a pane in copy mode would swallow the paste.
//   - load-buffer -: the text comes on stdin, so its size has no limit.
//   - paste-buffer -p: bracketed-paste markers when the program asked for
//     them, so Claude Code sees one paste and a newline does not submit.
//     -r keeps line feeds as they are, as send-keys did. -d drops the buffer.
func pasteSteps(target, buffer string) [][]string {
	return [][]string{
		{"copy-mode", "-q", "-t", target},
		{"load-buffer", "-b", buffer, "-"},
		{"paste-buffer", "-p", "-r", "-d", "-b", buffer, "-t", target},
	}
}

// pasteToPane pastes text into target on the default tmux server.
func pasteToPane(target, text string) error {
	return pasteVia(nil, target, text)
}

// pasteVia pastes text into target on the tmux server that server selects
// (for example -L <socket>); nil is the default server.
func pasteVia(server []string, target, text string) error {
	buffer := fmt.Sprintf("wall-paste-%d-%d", os.Getpid(), pasteSeq.Add(1))
	tmux := func(step ...string) *exec.Cmd {
		return exec.Command("tmux", append(append([]string{}, server...), step...)...)
	}
	for _, step := range pasteSteps(target, buffer) {
		cmd := tmux(step...)
		if step[0] == "load-buffer" {
			cmd.Stdin = strings.NewReader(text)
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			if step[0] == "paste-buffer" {
				tmux("delete-buffer", "-b", buffer).Run()
			}
			return fmt.Errorf("tmux %s: %v: %s", step[0], err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}
