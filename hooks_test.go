package main

import (
	"testing"
	"time"
)

func TestHookStatusAfterTheTurnEnds(t *testing.T) {
	ev := func(name, agent string) hookEvent {
		return hookEvent{SessionID: "s", CWD: "/p", EventName: name, AgentID: agent, ToolName: "Bash"}
	}
	cases := []struct {
		name   string
		events []hookEvent
		want   string
	}{
		{"stop right after a tool", []hookEvent{ev("PreToolUse", ""), ev("PostToolUse", ""), ev("Stop", "")}, "idle"},
		{"background subagent finishes after the turn", []hookEvent{ev("PostToolUse", ""), ev("Stop", ""), ev("SubagentStop", "a1")}, "idle"},
		{"background subagent runs a tool after the turn", []hookEvent{ev("Stop", ""), ev("PreToolUse", "a1"), ev("PostToolUse", "a1")}, "idle"},
		{"subagent tool during the turn", []hookEvent{ev("PreToolUse", ""), ev("PreToolUse", "a1")}, "working"},
		{"next prompt starts work again", []hookEvent{ev("Stop", ""), ev("PreToolUse", "")}, "working"},
		{"subagent asks for permission after the turn", []hookEvent{ev("Stop", ""), ev("PermissionRequest", "a1")}, "permission"},
	}
	for _, c := range cases {
		s := newHookStore()
		for _, e := range c.events {
			s.processEvent(e)
		}
		if got := s.sessions["s"].Status; got != c.want {
			t.Errorf("%s: status %q, want %q", c.name, got, c.want)
		}
	}
}

func TestHookStatusStale(t *testing.T) {
	old := time.Now().Add(-3 * time.Minute)
	cases := []struct {
		status  string
		updated time.Time
		want    bool
	}{
		{"working", old, true},
		{"error", old, true},
		{"working", time.Now(), false},
		{"idle", old, false},
		{"permission", old, false},
	}
	for _, c := range cases {
		if got := !(&hookState{Status: c.status, UpdatedAt: c.updated}).current(); got != c.want {
			t.Errorf("%s updated %v ago: stale %v, want %v", c.status, time.Since(c.updated).Round(time.Second), got, c.want)
		}
	}
}
