package vbash

import (
	"context"
	"strings"
	"sync"
	"testing"
)

// 作业 id 只用于让宿主把同一条管道的各段归进同一个进程组：
// 同一条管道各段必须同 id，不同管道必须不同 id，单条命令也要拿到非 0 id。
// 命令替换是另一个作业（各自进 runPipeline），不能继承外层 id。
func TestJobIDPerPipeline(t *testing.T) {
	dir := t.TempDir()
	names := []string{"a1", "a2", "a3", "b1", "b2", "c", "d1", "d2", "inner"}
	for _, n := range names {
		writeTool(t, dir, n, true)
	}

	var mu sync.Mutex
	ids := map[string]uint32{}
	cfg := Config{
		Dir:       dir,
		Home:      dir,
		Env:       []string{"PATH=" + dir},
		Stdout:    &strings.Builder{},
		Stderr:    &strings.Builder{},
		Stdin:     strings.NewReader(""),
		ShellName: "/bin/bash",
		Handler: func(_ context.Context, r *Runner, _ string, argv []string, _ *IO) (int, error) {
			mu.Lock()
			defer mu.Unlock()
			ids[argv[0]] = r.JobID()
			return 0, nil
		},
	}

	// 末段的 `$(inner)` 是命令替换：inner 自己是另一个作业。
	src := "a1 | a2 | a3 ; b1 | b2 ; c ; d1 | d2 $(inner)"
	if _, err := RunScript(context.Background(), src, cfg); err != nil {
		t.Fatal(err)
	}

	mu.Lock()
	defer mu.Unlock()
	for _, n := range names {
		if ids[n] == 0 {
			t.Fatalf("%s 没拿到作业 id（Handler 未被调用？）: %v", n, ids)
		}
	}
	if ids["a1"] != ids["a2"] || ids["a2"] != ids["a3"] {
		t.Errorf("同一条管道的各段应共用作业 id: %v", ids)
	}
	if ids["b1"] != ids["b2"] {
		t.Errorf("第二条管道的各段应共用作业 id: %v", ids)
	}
	if ids["d1"] != ids["d2"] {
		t.Errorf("第三条管道的各段应共用作业 id: %v", ids)
	}
	if ids["a1"] == ids["b1"] || ids["a1"] == ids["d1"] || ids["b1"] == ids["d1"] {
		t.Errorf("不同管道应拿到不同作业 id: %v", ids)
	}
	if ids["c"] == ids["a1"] || ids["c"] == ids["b1"] || ids["c"] == ids["d1"] {
		t.Errorf("单条命令应拿到自己的作业 id: %v", ids)
	}
	if ids["inner"] == ids["d1"] || ids["inner"] == ids["d2"] {
		t.Errorf("命令替换是另一个作业，不应继承外层 id: %v", ids)
	}
}
