package lms

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

type Runner struct {
	Path    string
	Timeout time.Duration
}

func (r Runner) run(ctx context.Context, args ...string) ([]byte, error) {
	cmdCtx, cancel := context.WithTimeout(ctx, r.Timeout)
	defer cancel()

	cmd := exec.CommandContext(cmdCtx, r.Path, args...)
	var stdout bytes.Buffer
	cmd.Stdout = &stdout
	// Stderr is discarded (nil means /dev/null), never captured: errors from
	// this function are logged, and the exporter must not copy anything lms
	// prints into its logs. The exit status is enough to alert on; run the
	// same lms command by hand to see its message.
	cmd.Stderr = nil
	name := "lms " + strings.Join(args, " ")
	if err := cmd.Run(); err != nil {
		if cmdCtx.Err() != nil {
			return nil, fmt.Errorf("%s: %w", name, cmdCtx.Err())
		}
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return stdout.Bytes(), nil
}

func (r Runner) DaemonStatus(ctx context.Context) (DaemonStatus, error) {
	data, err := r.run(ctx, "daemon", "status", "--json")
	if err != nil {
		return DaemonStatus{}, err
	}
	return ParseDaemonStatus(data)
}

func (r Runner) Models(ctx context.Context) ([]Model, error) {
	data, err := r.run(ctx, "ps", "--json")
	if err != nil {
		return nil, err
	}
	return ParseModels(data)
}
