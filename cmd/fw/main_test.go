package main

import "testing"

func TestDispatchUnknownCommand(t *testing.T) {
	// 64 (EX_USAGE), NOT 2. Exit 2 is reserved exclusively for gate denial.
	if code := dispatch([]string{"fw", "nonsense"}); code != 64 {
		t.Fatalf("unknown command: got exit %d, want 64", code)
	}
}

func TestDispatchVersion(t *testing.T) {
	if code := dispatch([]string{"fw", "version"}); code != 0 {
		t.Fatalf("version: got exit %d, want 0", code)
	}
}

func TestDispatchNoArgs(t *testing.T) {
	if code := dispatch([]string{"fw"}); code != 64 {
		t.Fatalf("no args: got exit %d, want 64", code)
	}
}
