package main

import (
	"bytes"
	"testing"
)

func TestLogPrefixColor(t *testing.T) {
	for _, tc := range []struct {
		name, noColor, want string
	}{
		{"default", "", "\x1b[32mworker | \x1b[mhello\n"},
		{"no color", "1", "worker | hello\n"},
		{"nonempty value", "0", "worker | hello\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("NO_COLOR", tc.noColor)
			previousOut := out
			previousTime := *logTime
			t.Cleanup(func() { out, *logTime = previousOut, previousTime })
			var buf bytes.Buffer
			out, *logTime = &buf, false
			(&clogger{name: "worker"}).writeBuffers([]byte("hello\n"))
			if got := buf.String(); got != tc.want {
				t.Errorf("output = %q, want %q", got, tc.want)
			}
		})
	}
}
