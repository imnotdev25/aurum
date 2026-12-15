package eval

import (
	"context"
	"strings"
	"testing"
)

func TestRunOfflineHarnessSuite(t *testing.T) {
	rep := RunOfflineSuite(context.Background())
	t.Log("\n" + FormatReport(rep))
	if rep.Total != 5 || rep.Passed != 5 {
		t.Fatalf("expected 5/5 offline harness tasks passing, got %d/%d:\n%s",
			rep.Passed, rep.Total, FormatReport(rep))
	}
	if rep.SavedBytes <= 0 {
		t.Fatalf("expected non-zero SavedBytes from Refinery benchmark, got %d", rep.SavedBytes)
	}
	if !strings.Contains(FormatReport(rep), "100.0%") {
		t.Fatalf("expected formatted pass rate in report")
	}
}
