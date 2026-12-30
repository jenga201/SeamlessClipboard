package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDesktopEntry(t *testing.T) {
	got := desktopEntry(`/home/a b/100%/$x"`, []string{"start"})
	want := `Exec="/home/a b/100%%/\\$x\\"" "start"` + "\n"
	if !strings.Contains(got, want) {
		t.Errorf("got %s, want %s", got, want)
	}
}

func TestLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lock")
	unlock, err := lock(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lock(path, 0); err == nil {
		t.Error("the file was locked twice")
	}
	time.AfterFunc(200*time.Millisecond, unlock)
	if _, err := lock(path, 5*time.Second); err != nil {
		t.Error(err)
	}
}

func TestAutoUpdate(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if autoUpdate(path) {
		t.Error("on without a config")
	}
	for text, want := range map[string]bool{
		`{}`: true, `{"peers":[]}`: true, `{"auto_update":true}`: true, `{"auto_update":false}`: false, `{"auto_up`: false,
	} {
		os.WriteFile(path, []byte(text), 0o600)
		if autoUpdate(path) != want {
			t.Errorf("%s: want %v", text, want)
		}
	}
}
