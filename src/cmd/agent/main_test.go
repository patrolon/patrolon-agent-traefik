package main

import (
	"context"
	"io"
	"testing"
)

func TestRunRefuses(t *testing.T) {
	empty := func(string) string { return "" }
	ctx := context.Background()
	if err := run(ctx, []string{"reboot"}, empty, io.Discard); err == nil {
		t.Error("unknown command accepted")
	}
	if err := run(ctx, nil, empty, io.Discard); err == nil {
		t.Error("ran without settings")
	}
}
