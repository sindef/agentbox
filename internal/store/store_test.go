package store

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"agentbox/internal/crypto"
)

func TestStoreEncryptedCRUD(t *testing.T) {
	dir := t.TempDir()
	v, err := crypto.Open(dir, "")
	if err != nil {
		t.Fatalf("open vault: %v", err)
	}
	info, err := os.Stat(filepath.Join(dir, "master.key"))
	if err != nil {
		t.Fatalf("stat master.key: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("master.key mode = %o, want 0600", info.Mode().Perm())
	}
	s, err := Open(dir, v)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	defer s.Close()

	if err := s.SeedProviders(map[string]string{"opencode": "oc_sk_secret123"}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	key, err := s.GetProviderKey("opencode")
	if err != nil || key != "oc_sk_secret123" {
		t.Fatalf("got key %q err %v", key, err)
	}
	if err := s.SeedProviders(map[string]string{"opencode": "oc_sk_should_not_override"}); err != nil {
		t.Fatalf("re-seed: %v", err)
	}
	key, _ = s.GetProviderKey("opencode")
	if key != "oc_sk_secret123" {
		t.Fatalf("seed overwrote existing key: %q", key)
	}

	raw, _ := os.ReadFile(filepath.Join(dir, "agentbox.db"))
	if bytes.Contains(raw, []byte("oc_sk_secret123")) {
		t.Fatal("plaintext provider key found in sqlite file")
	}

	prof := Profile{ID: "p1", Name: "card", Env: "CARD_PIN=9999", Context: "4242-secret"}
	if err := s.SaveProfile(prof); err != nil {
		t.Fatalf("save profile: %v", err)
	}
	gotProf, err := s.GetProfile("p1")
	if err != nil || gotProf.Env != prof.Env || gotProf.Context != prof.Context {
		t.Fatalf("get profile mismatch: %+v err=%v", gotProf, err)
	}
	if err := s.SaveProfile(Profile{ID: "p1", Name: "card-v2", Env: "A=1", Context: "ctx"}); err != nil {
		t.Fatalf("update profile: %v", err)
	}
	profs, err := s.ListProfiles()
	if err != nil || len(profs) != 1 || profs[0].Name != "card-v2" {
		t.Fatalf("list profiles: %+v err=%v", profs, err)
	}

	g := Goal{
		ID:           "g1",
		Title:        "ship feature",
		Prompt:       "build it",
		Model:        "opencode-anthropic/claude-sonnet-4-5",
		Runner:       "opencode",
		LoopMode:     "fresh",
		Status:       "running",
		ProfileIDs:   []string{"p1"},
		AdhocEnv:     "FOO=bar",
		AdhocContext: "secret-ctx",
	}
	if err := s.CreateGoal(g); err != nil {
		t.Fatalf("create goal: %v", err)
	}
	wake := time.Now().Add(time.Hour).Truncate(time.Second)
	if err := s.UpdateGoalState("g1", "sleeping", "wait", wake, 3); err != nil {
		t.Fatalf("update state: %v", err)
	}
	if err := s.AddGoalUsage("g1", 2, 100, 50); err != nil {
		t.Fatalf("add usage: %v", err)
	}
	gotG, err := s.GetGoal("g1")
	if err != nil {
		t.Fatalf("get goal: %v", err)
	}
	if gotG.Status != "sleeping" || gotG.Iteration != 3 || !gotG.WakeAt.Equal(wake) || gotG.ReqCount != 2 || gotG.InputTokens != 100 || gotG.OutputTokens != 50 {
		t.Fatalf("unexpected goal: %+v", gotG)
	}
	if gotG.AdhocEnv != "FOO=bar" || gotG.AdhocContext != "secret-ctx" || len(gotG.ProfileIDs) != 1 {
		t.Fatalf("unexpected goal secrets: %+v", gotG)
	}

	if _, err := s.AppendEvent("g1", "system", "started"); err != nil {
		t.Fatalf("append event: %v", err)
	}
	if _, err := s.AppendEvent("g1", "text", "hello"); err != nil {
		t.Fatalf("append event: %v", err)
	}
	evs, err := s.ListEvents("g1", 10)
	if err != nil || len(evs) != 2 || evs[0].Text != "started" || evs[1].Text != "hello" {
		t.Fatalf("list events: %+v err=%v", evs, err)
	}

	if err := s.DeleteGoal("g1"); err != nil {
		t.Fatalf("delete goal: %v", err)
	}
	evs, err = s.ListEvents("g1", 10)
	if err != nil || len(evs) != 0 {
		t.Fatalf("expected cascade delete events, got %+v err=%v", evs, err)
	}
}
