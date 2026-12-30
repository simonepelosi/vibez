package main

import "testing"

func TestMainMemoryLimitAndExecute(t *testing.T) {
	origExec := executeCmd
	origSetMem := setMemoryLimit
	t.Cleanup(func() {
		executeCmd = origExec
		setMemoryLimit = origSetMem
	})

	t.Setenv("GOMEMLIMIT", "")
	var gotLimit int64
	var execCalls int
	setMemoryLimit = func(limit int64) int64 {
		gotLimit = limit
		return 0
	}
	executeCmd = func() {
		execCalls++
	}

	main()
	if gotLimit != defaultMemoryLimitBytes {
		t.Fatalf("setMemoryLimit got %d, want %d", gotLimit, defaultMemoryLimitBytes)
	}
	if execCalls != 1 {
		t.Fatalf("executeCmd called %d times, want 1", execCalls)
	}

	t.Setenv("GOMEMLIMIT", "64MiB")
	gotLimit = 0
	main()
	if gotLimit != 0 {
		t.Fatalf("setMemoryLimit called with %d when GOMEMLIMIT is set", gotLimit)
	}
	if execCalls != 2 {
		t.Fatalf("executeCmd called %d times, want 2", execCalls)
	}
}
