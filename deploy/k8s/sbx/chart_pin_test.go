package sbx

import (
	"os"
	"strings"
	"testing"
)

func TestChartPin(t *testing.T) {
	t.Parallel()
	if ChartVersion != "0.1.12" {
		t.Errorf("ChartVersion = %q, want 0.1.12", ChartVersion)
	}
	if ChartDigest != "sha256:b54e51396fbbbb1ef00b9272590a261c62455ea880ce6f6c0f4c15dbcb3afd94" {
		t.Errorf("ChartDigest = %q, want the 0.1.12 chart digest", ChartDigest)
	}
	raw, err := os.ReadFile("../kind/common.sh")
	if err != nil {
		t.Fatalf("reading ../kind/common.sh: %v", err)
	}
	if !strings.Contains(string(raw), "\nCHART_VERSION=\""+ChartVersion+"\"") {
		t.Errorf("../kind/common.sh does not set CHART_VERSION to %q", ChartVersion)
	}
}
