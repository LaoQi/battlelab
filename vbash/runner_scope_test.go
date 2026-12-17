package vbash

import (
	"context"
	"strings"
	"testing"
)

func TestRunnerScope(t *testing.T) {
	cases := []struct {
		name, script, out string
		code              int
	}{
		{"exec pipe output", `exec echo piped | { read -r line; echo "read:$line"; }`, "read:piped\n", 0},
		{"exec pipe input", `echo piped | exec read -r line; echo $?`, "0\n", 0},
		{"exit first segment", `exit 7 | true; echo after`, "after\n", 0},
		{"exit last segment", `true | exit 7; echo status=$?`, "status=7\n", 0},
		{"rightmost pipefail", `set -o pipefail; exit 3 | exit 7 | true`, "", 7},
		{"subshell pipefail", `set -o pipefail; ( false | true ); echo status=$?`, "status=1\n", 0},
		{"substitution pipefail", `set -o pipefail; x=$(false | true); echo status=$?`, "status=1\n", 0},
		{"substitution exit", `x=$(echo value; exit 9; echo bad); echo "$?:$x"`, "9:value\n", 0},
		{"substitution input", `echo piped | { x=$(read -r line; echo "$line"); echo "read:$x"; }`, "read:piped\n", 0},
		{"compound expansion io", `{ x=$(echo scoped >&2); } 2>&1; echo after`, "scoped\nafter\n", 0},
		{"function expansion io", `f() { x=$(echo scoped >&2); } 2>&1; f; echo after`, "scoped\nafter\n", 0},
		{"function subshell return", `f() (return 7); f; echo status=$?`, "status=7\n", 0},
		{"or final failure", `set -e; false || false; echo bad`, "", 1},
		{"or final compound failure", `set -e; false || { false; echo bad; }; echo bad`, "", 1},
		{"condition exemptions", `set -e; if (false; true); then echo if; fi; ! { false; echo negated; }; echo after`, "if\nnegated\nafter\n", 0},
		{"compound exempt status", `set -e; { false && true; }; echo after`, "after\n", 0},
		{"subshell nonzero status", `set -e; ( false && true ); echo bad`, "", 1},
		{"nonfinal segment local errexit", `set -e; { false; echo bad; } | { if read -r line; then echo "$line"; fi; }; echo after`, "after\n", 0},
		{"pipeline condition reaches both segments", `set -e; if { false; echo bad; } | { false; if read -r line; then echo "$line"; fi; echo tail; }; then echo after; fi`, "bad\ntail\nafter\n", 0},
		{"final segment not exempt", `set -e; true | { false; echo bad; }; echo bad`, "", 1},
		{"substitution clears errexit", `set -e; x=$(false; echo ok); echo "$x"`, "ok\n", 0},
		{"substitution sets errexit", `set -e; x=$(set -e; false; echo bad); echo bad`, "", 1},
		{"substitution condition exempt", `set -e; if x=$(set -e; false; echo ok); then echo "$x"; fi`, "ok\n", 0},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			var out, stderr strings.Builder
			code, err := RunScript(context.Background(), tt.script, Config{Stdout: &out, Stderr: &stderr})
			if err != nil || code != tt.code || out.String() != tt.out || stderr.Len() != 0 {
				t.Fatalf("code=%d stdout=%q stderr=%q err=%v; want code=%d stdout=%q", code, out.String(), stderr.String(), err, tt.code, tt.out)
			}
		})
	}
}
