package restream

import (
	"strings"
	"testing"
)

func TestWithoutKey(t *testing.T) {
	const key = "live_1234+abc?bandwidthtest=true"
	for _, text := range []string{"no stream " + key, "no stream live_1234+abc", "no stream live_1234%2Babc%3Fbandwidthtest%3Dtrue"} {
		if x := withoutKey(text, key); strings.Contains(x, "1234") || !strings.HasPrefix(x, "no stream ***") {
			t.Errorf("%q", x)
		}
	}
	if x := withoutKey("refused", ""); x != "refused" {
		t.Error(x)
	}
}
