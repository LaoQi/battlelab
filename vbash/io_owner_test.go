package vbash

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestPersistentFDRedirections(t *testing.T) {
	cases := []struct {
		name, script, out string
		files             map[string]string
	}{
		{"read write aliases", `exec 3<> data 4<&3; read -r -u 4 line; exec 3>&-; echo "$line"; echo replacement >&4`, "first\n", map[string]string{"data": "first\nreplacement\n"}},
		{"shared stdout stderr", `exec 4>&1 &> log; echo out; exec 1>&4; echo err >&2; echo visible`, "visible\n", map[string]string{"log": "out\nerr\n"}},
		{"child private close", `exec 3> log; (echo child >&3; exec 3>&-); echo parent >&3`, "", map[string]string{"log": "child\nparent\n"}},
		{"failed exec", `exec 3> log; exec 3> bad 4>&9; echo status=$?; echo old >&3`, "status=1\n", map[string]string{"log": "old\n", "bad": ""}},
		{"overlay keeps unmasked changes", `exec 3> log; f() { exec 4>&3; exec 3> inner; echo function >&3; }; { f; echo brace >&3; } 3> outer; echo parent >&3; echo alias >&4`, "", map[string]string{"log": "parent\n", "outer": "alias\n", "inner": "function\nbrace\n"}},
		{"function redirects restore", `f() { exec 3>&1 1> inner; echo function; } > outer; f; echo parent; echo alias >&3`, "parent\n", map[string]string{"outer": "alias\n", "inner": "function\n"}},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			if tt.name == "read write aliases" {
				writeFile(t, dir, "data", "first\n")
			}
			var out strings.Builder
			code, err := RunScript(context.Background(), tt.script, Config{Dir: dir, Stdout: &out})
			if err != nil || code != 0 || out.String() != tt.out {
				t.Fatalf("code=%d err=%v stdout=%q, want stdout=%q", code, err, out.String(), tt.out)
			}
			for path, want := range tt.files {
				if got := readFileT(t, dir, path); got != want {
					t.Errorf("%s = %q, want %q", path, got, want)
				}
			}
		})
	}
}

func TestFDOwnersCloseAtScopeBoundaries(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	borrowed, err := os.CreateTemp(dir, "borrowed")
	if err != nil {
		t.Fatal(err)
	}
	defer borrowed.Close()
	var fd *os.File
	var captures []*os.File
	cfg := Config{Dir: dir, Stdout: borrowed, Handler: func(_ context.Context, _ *Runner, _ string, argv []string, io *IO) (int, error) {
		switch argv[1] {
		case "record":
			fd = io.Out.(*os.File)
			captures = append(captures, fd)
		case "alias":
			if io.Out != fd {
				t.Errorf("duplicate does not preserve the native file")
			}
			if _, err := fd.Stat(); err != nil {
				t.Errorf("original closed while alias is active: %v", err)
			}
		case "closed":
			if _, err := fd.Stat(); !errors.Is(err, os.ErrClosed) {
				t.Errorf("file still open: %v", err)
			}
		}
		return 0, nil
	}}
	r := NewRunner(context.Background(), cfg)
	call := strconv.Quote(plat.FromHost(exe))
	for _, src := range []string{
		call + ` record > temp; ` + call + ` closed`,
		`exec 3> persistent 4>&3; ` + call + ` record >&3; exec 3> replaced; ` + call + ` alias >&4; exec 4>&-; ` + call + ` closed`,
		`exec > scope; ` + call + ` record`,
		`echo borrowed`,
	} {
		list, err := Parse(src)
		if err != nil {
			t.Fatal(err)
		}
		if code, err := r.RunList(list); code != 0 || err != nil {
			t.Fatalf("code=%d err=%v", code, err)
		}
	}
	for _, f := range captures {
		if _, err := f.Stat(); !errors.Is(err, os.ErrClosed) {
			t.Errorf("%s still open: %v", f.Name(), err)
		}
	}
	if got := readFileT(t, dir, filepath.Base(borrowed.Name())); got != "borrowed\n" {
		t.Errorf("injected stdout lost: got %q", got)
	}
	if _, err := borrowed.Stat(); err != nil {
		t.Errorf("injected stdout was closed: %v", err)
	}
}

func TestBackgroundKeepsInheritedFDOwners(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	ready := make(chan struct{})
	resume := make(chan struct{})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r := NewRunner(ctx, Config{Dir: dir, Handler: func(ctx context.Context, _ *Runner, _ string, argv []string, io *IO) (int, error) {
		close(ready)
		select {
		case <-resume:
			return 0, nil
		case <-time.After(5 * time.Second):
			return 1, ctx.Err()
		}
	}})
	list, err := Parse(`exec 3> log; { ` + strconv.Quote(plat.FromHost(exe)) + `; echo background >&3; } &`)
	if err != nil {
		t.Fatal(err)
	}
	if code, err := r.RunList(list); code != 0 || err != nil {
		t.Fatalf("code=%d err=%v", code, err)
	}
	select {
	case <-ready:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	close(resume)
	for _, j := range r.jobs.pending() {
		select {
		case <-j.done:
			if j.code != 0 {
				t.Errorf("job code=%d", j.code)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if got := readFileT(t, dir, "log"); got != "background\n" {
		t.Errorf("background output %q", got)
	}
}
