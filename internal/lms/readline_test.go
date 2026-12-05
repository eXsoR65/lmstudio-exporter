package lms

import (
	"bufio"
	"errors"
	"io"
	"strings"
	"testing"
)

func readAll(t *testing.T, input string, limit int) (lines []string, errs []error) {
	t.Helper()
	r := bufio.NewReaderSize(strings.NewReader(input), 16) // tiny window forces ErrBufferFull paths
	var buf []byte
	for range 1000 {
		line, err := readLine(r, buf, limit)
		if errors.Is(err, io.EOF) {
			return lines, errs
		}
		if err != nil {
			errs = append(errs, err)
		} else {
			lines = append(lines, string(line))
		}
		buf = line[:0]
	}
	t.Fatal("readLine did not reach EOF")
	return nil, nil
}

func TestReadLine(t *testing.T) {
	big := strings.Repeat("y", 200*1024) // over bufio.Scanner's 64 KiB default
	tests := []struct {
		name      string
		input     string
		limit     int
		wantLines []string
		wantErrs  int
	}{
		{name: "lines", input: "a\nbb\n", limit: 100, wantLines: []string{"a", "bb"}},
		{name: "crlf", input: "a\r\nb\r\n", limit: 100, wantLines: []string{"a", "b"}},
		{name: "final line without newline", input: "a\nlast", limit: 100, wantLines: []string{"a", "last"}},
		{name: "empty lines kept as empty", input: "\n\na\n", limit: 100, wantLines: []string{"", "", "a"}},
		{name: "line over 64 KiB", input: big + "\nnext\n", limit: 1 << 20, wantLines: []string{big, "next"}},
		{
			// The over-limit line costs one error; reading continues.
			name: "over limit is drained, next line survives", input: strings.Repeat("z", 100) + "\nok\n",
			limit: 50, wantLines: []string{"ok"}, wantErrs: 1,
		},
		{name: "over limit at EOF", input: "ok\n" + strings.Repeat("z", 100), limit: 50, wantLines: []string{"ok"}, wantErrs: 1},
		{name: "exactly at limit", input: strings.Repeat("q", 50) + "\n", limit: 50, wantLines: []string{strings.Repeat("q", 50)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lines, errs := readAll(t, tt.input, tt.limit)
			if len(errs) != tt.wantErrs {
				t.Fatalf("errors = %v, want %d", errs, tt.wantErrs)
			}
			for _, err := range errs {
				if !errors.Is(err, ErrLineTooLong) {
					t.Fatalf("unexpected error %v", err)
				}
			}
			if strings.Join(lines, "|") != strings.Join(tt.wantLines, "|") {
				t.Fatalf("lines = %d %q..., want %d", len(lines), truncate(lines), len(tt.wantLines))
			}
		})
	}
}

func truncate(lines []string) []string {
	out := make([]string, len(lines))
	for i, l := range lines {
		if len(l) > 20 {
			l = l[:20] + "..."
		}
		out[i] = l
	}
	return out
}
