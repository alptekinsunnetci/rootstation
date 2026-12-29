package agent

import "testing"

func TestAgentClasses(t *testing.T) {
	for ua, want := range map[string]Class{
		"VLC/3.0.20 LibVLC/3.0.20": {"VLC", "Diğer"},
		"Mozilla/5.0 (iPhone; CPU iPhone OS 18_0 like Mac OS X) AppleWebKit/605 Version/18.0 Mobile Safari/604.1": {"Safari", "Telefon"},
		"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 Chrome/140.0 Safari/537.36 Edg/140.0":       {"Edge", "Bilgisayar"},
		"": {"Diğer", "Diğer"},
	} {
		if got := Classify(ua); got != want {
			t.Errorf("%q: %+v", ua, got)
		}
	}
}
