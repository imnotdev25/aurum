package router

import (
	"strings"
	"testing"
)

func TestEvaluateSplitProducesCalibrationMetrics(t *testing.T) {
	rep := EvaluateSplit(nil, 5)
	if rep.Examples == 0 {
		t.Fatal("expected non-zero seed examples")
	}
	if rep.ModeAccuracy < 0.70 {
		t.Fatalf("mode accuracy too low: %.2f", rep.ModeAccuracy)
	}
	if rep.ECE < 0 || rep.ECE > 1 {
		t.Fatalf("invalid ECE: %.4f", rep.ECE)
	}
	if len(rep.PackF1) != len(Packs) {
		t.Fatalf("expected %d pack F1 scores, got %d", len(Packs), len(rep.PackF1))
	}
	formatted := FormatReport(rep)
	t.Log("\n" + formatted)
	if !strings.Contains(formatted, "mode accuracy:") || !strings.Contains(formatted, "ECE:") {
		t.Fatalf("unexpected formatted report:\n%s", formatted)
	}
	if rep.PackF1["interact"] <= 0 {
		t.Fatalf("expected non-zero interact pack F1, got %.2f", rep.PackF1["interact"])
	}
	if rep.PackF1["search"] < 0.50 {
		t.Fatalf("expected search pack F1 >= 0.50, got %.2f", rep.PackF1["search"])
	}
}
