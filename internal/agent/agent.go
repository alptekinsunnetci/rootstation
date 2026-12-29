// Package agent reduces a User-Agent header to a coarse player and device type.
package agent

import "strings"

// Class is the coarse player type kept in statistics. The full
// User-Agent is never stored there, because it can help to single out a person.
type Class struct{ Player, Device string }

var players = []struct{ match, name string }{
	{"rootstation", "rootStation"}, {"vlc", "VLC"}, {"foobar2000", "foobar2000"}, {"winampmpeg", "Winamp"}, {"winamp", "Winamp"},
	{"itunes", "iTunes"}, {"applecoremedia", "Apple"}, {"sonos", "Sonos"}, {"tunein", "TuneIn"}, {"radio garden", "Radio Garden"},
	{"alexa", "Alexa"}, {"echo", "Alexa"}, {"googlecast", "Chromecast"}, {"crkey", "Chromecast"}, {"exoplayer", "Android"}, {"stagefright", "Android"},
	{"lavf", "FFmpeg"}, {"ffmpeg", "FFmpeg"}, {"mpv", "mpv"}, {"mplayer", "MPlayer"}, {"nsplayer", "Windows Media Player"}, {"windows-media-player", "Windows Media Player"},
	{"liquidsoap", "Liquidsoap"}, {"icecast", "Icecast"}, {"azuracast", "AzuraCast"}, {"edg/", "Edge"}, {"edga/", "Edge"}, {"opr/", "Opera"}, {"opera", "Opera"},
	{"samsungbrowser", "Samsung Internet"}, {"firefox", "Firefox"}, {"fxios", "Firefox"}, {"crios", "Chrome"}, {"chrome", "Chrome"}, {"safari", "Safari"},
	{"okhttp", "Android"}, {"dalvik", "Android"}, {"curl", "curl"}, {"wget", "Wget"}, {"bot", "Bot"},
}

// Classify never fails; unknown players are grouped under "Diğer".
func Classify(ua string) Class {
	l := strings.ToLower(ua)
	c := Class{Player: "Diğer", Device: "Diğer"}
	for _, p := range players {
		if strings.Contains(l, p.match) {
			c.Player = p.name
			break
		}
	}
	has := func(s ...string) bool {
		for _, x := range s {
			if strings.Contains(l, x) {
				return true
			}
		}
		return false
	}
	switch {
	case has("sonos", "alexa", "echo", "crkey", "googlecast"):
		c.Device = "Akıllı hoparlör"
	case has("ipad", "tablet"):
		c.Device = "Tablet"
	case has("iphone", "android", "mobile"):
		c.Device = "Telefon"
	case has("windows", "macintosh", "x11", "linux"):
		c.Device = "Bilgisayar"
	}
	return c
}
