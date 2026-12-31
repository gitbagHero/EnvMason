package versiondata

import "testing"

func TestToolNodeRequirements(t *testing.T) {
	const ranges = "^22.22.2 || ^24.15.0 || >=26.0.0"
	for _, tc := range []struct {
		expr, version string
		want          bool
	}{
		{ranges, "22.22.1", false}, {ranges, "22.22.2", true}, {ranges, "22.23.0", true},
		{ranges, "23.1.0", false}, {ranges, "24.15.0", true}, {ranges, "25.9.1", false},
		{ranges, "26.0.0", true}, {ranges, "27.0.0", true}, {ranges, "v26.0.0", false},
		{">=18", "18.0.0", true}, {">=18", "17.9.9", false}, {">=18", "18.0.0-beta", false},
	} {
		if (ToolRelease{Name: "corepack", NodeEngine: tc.expr}).SupportsNode(tc.version) != tc.want {
			t.Errorf("wrong result for %+v", tc)
		}
	}
	for _, expr := range []string{"", ">=18 ||", ">=18 || *", ">=18.2", "^0.9.0", ">=v1.0.0", ">=01", ">=1.0.0+build", ">=1.0.0-beta", "~1.0.0", "^18", ">=18\n"} {
		if (ToolRelease{Name: "pnpm", NodeEngine: expr}).SupportsNode("26.0.0") {
			t.Errorf("accepted %q", expr)
		}
	}
	if !(ToolRelease{Name: nativePNPM}).SupportsNode("26.0.0") || (ToolRelease{Name: nativePNPM, NodeEngine: ">=27"}).SupportsNode("26.0.0") {
		t.Fatal("invalid platform exception")
	}
}
