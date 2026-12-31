package main

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/BrandonDHaskell/RADAR/internal/match"
)

func TestSyncError(t *testing.T) {
	tests := []struct {
		name         string
		failedBoards int
		res          match.PipelineResult
		pipelineErr  error
		want         []string // substrings; none means success
	}{
		{name: "clean run"},
		{name: "one board failed", failedBoards: 1, want: []string{"1 of 3 boards failed"}},
		{name: "pipeline error", pipelineErr: errors.New("boom"), want: []string{"evaluation pipeline: boom"}},
		{name: "some verdicts failed", res: match.PipelineResult{VerdictsRequested: 5, VerdictsFailed: 4}},
		{
			name: "all verdicts failed",
			res:  match.PipelineResult{VerdictsRequested: 5, VerdictsFailed: 5},
			want: []string{"all 5 requested verdicts failed"},
		},
		{
			name: "everything is reported together", failedBoards: 2, pipelineErr: errors.New("boom"),
			want: []string{"2 of 3 boards failed", "boom"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := syncError(3, tt.failedBoards, tt.res, tt.pipelineErr)
			if (err != nil) != (len(tt.want) > 0) {
				t.Fatalf("syncError() = %v, want failure = %v", err, len(tt.want) > 0)
			}
			for _, want := range tt.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("syncError() = %q, missing %q", err, want)
				}
			}
		})
	}
}

func TestPrintVerdictFailuresLimitsOutput(t *testing.T) {
	var buf bytes.Buffer
	printVerdictFailures(&buf, []string{"a", "b", "c", "d", "e"})
	want := "warning: a\nwarning: b\nwarning: c\nwarning: and 2 more failed verdicts\n"
	if buf.String() != want {
		t.Errorf("printVerdictFailures() = %q, want %q", buf.String(), want)
	}

	buf.Reset()
	printVerdictFailures(&buf, nil)
	if buf.Len() != 0 {
		t.Errorf("printVerdictFailures(nil) = %q, want no output", buf.String())
	}
}
