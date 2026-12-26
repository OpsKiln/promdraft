package auth

import (
	"testing"
	"time"
)

func TestHash(t *testing.T) {
	h := Hash("correct horse battery")
	if !Verify(h, "correct horse battery") || Verify(h, "correct horse batterz") || Verify("", "") || Verify("$x", "") {
		t.Fatal("wrong verdict")
	}
	if h == Hash("correct horse battery") {
		t.Fatal("no salt")
	}
}

func TestPolicy(t *testing.T) {
	for _, p := range []string{"", "short", "aaaaaaaaaaaaaaaa", "alice is my name 1"} {
		if CheckPassword("alice", p) == nil {
			t.Errorf("%q passed", p)
		}
	}
	if err := CheckPassword("alice", "correct horse battery"); err != nil {
		t.Error(err)
	}
}

func TestLimiter(t *testing.T) {
	now := time.Unix(0, 0)
	l := NewLimiter(time.Minute)
	l.Now = func() time.Time { return now }
	if !l.Take("a", 2) || !l.Take("a", 2) || l.Take("a", 2) || !l.Take("b", 2) {
		t.Fatal("wrong count")
	}
	now = now.Add(time.Minute)
	if !l.Take("a", 2) {
		t.Fatal("the window does not move")
	}
}
