package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"roostack.cloud/roostack/internal/config"
	"roostack.cloud/roostack/internal/node"
	"roostack.cloud/roostack/internal/store"
)

type fakeImages struct {
	answers []node.HandoverImages
	err     error
	asked   int
}

func (f *fakeImages) PrepareImages(context.Context) (node.HandoverImages, error) {
	f.asked++
	if f.err != nil {
		return node.HandoverImages{}, f.err
	}
	a := f.answers[min(f.asked, len(f.answers))-1]
	return a, nil
}

// The hand-over waits for the new controller's download of Caddy and
// CrowdSec, and continues, saying so, if it fails or takes too long.
func TestPrepareImages(t *testing.T) {
	imagesEvery = time.Millisecond
	t.Cleanup(func() { imagesEvery = 5 * time.Second })
	var said []string
	say := func(f string, a ...any) { said = append(said, fmt.Sprintf(f, a...)) }
	ctx := context.Background()

	f := &fakeImages{answers: []node.HandoverImages{{}, {}, {Done: true}}}
	prepareImages(ctx, f, "pi", say)
	if f.asked != 3 || len(said) != 1 || !strings.HasPrefix(said[0], "Downloading what pi needs") {
		t.Errorf("asked %d times, said %q", f.asked, said)
	}

	said = nil
	prepareImages(ctx, &fakeImages{answers: []node.HandoverImages{{Done: true, Err: "no space left"}}}, "pi", say)
	if len(said) != 2 || !strings.Contains(said[1], "couldn't download them (no space left)") {
		t.Errorf("said %q", said)
	}

	said = nil
	prepareImages(ctx, &fakeImages{err: errors.New("not found")}, "pi", say)
	if len(said) != 2 || !strings.Contains(said[1], "public services will wait for it") {
		t.Errorf("said %q", said)
	}

	said = nil
	imagesWait = 5 * time.Millisecond
	t.Cleanup(func() { imagesWait = 15 * time.Minute })
	prepareImages(ctx, &fakeImages{answers: []node.HandoverImages{{}}}, "pi", say)
	if len(said) != 2 || !strings.Contains(said[1], "is still downloading them") {
		t.Errorf("said %q", said)
	}
}

// The devices a hand-over leaves needing new settings: those sending only
// the lab's address, and at home those sending the home's networks only
// when the lab is leaving home.
func TestDevicesToRemake(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(filepath.Join(t.TempDir(), "roostack.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sam, err := st.CreateUser(ctx, store.User{Username: "sam", PasswordHash: "x", Role: "owner"})
	if err != nil {
		t.Fatal(err)
	}
	for i, d := range []store.VPNDevice{{Name: "lab"}, {Name: "home", Home: true}, {Name: "all", Internet: true}} {
		d.UserID, d.PublicKey = sam, fmt.Sprintf("a2V5LWtleS1rZXkta2V5LWtleS1rZXkta2V5LWtleS0%d", i)
		if _, err := st.AddVPNDevice(ctx, d, 0); err != nil {
			t.Fatal(err)
		}
	}
	if n := devicesToRemake(ctx, st, config.NetworkHome, false); n != 1 {
		t.Errorf("at home: %d", n)
	}
	if n := devicesToRemake(ctx, st, config.NetworkHome, true); n != 2 {
		t.Errorf("leaving home: %d", n)
	}
	if n := devicesToRemake(ctx, st, config.NetworkInternet, false); n != 2 {
		t.Errorf("on the internet: %d", n)
	}
}
