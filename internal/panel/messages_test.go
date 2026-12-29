package panel

import (
	"io/fs"
	"os"
	"regexp"
	"strings"
	"testing"
)

// The interface recognises messages by their text, so a changed text must be
// changed in web/src/messages.ts, too.
func TestTranslatedMessagesExist(t *testing.T) {
	list, err := os.ReadFile("../../web/src/messages.ts")
	if err != nil {
		t.Fatal(err)
	}
	var code strings.Builder
	err = fs.WalkDir(os.DirFS(".."), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		b, err := os.ReadFile("../" + path)
		code.Write(b)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	keys := regexp.MustCompile(`(?m)^  '(.+?)': \(a?\) =>`).FindAllSubmatch(list, -1)
	if len(keys) < 30 {
		t.Fatal("the list was not understood:", len(keys))
	}
	for _, k := range keys {
		if !strings.Contains(code.String(), `"`+string(k[1])+`"`) {
			t.Errorf("no such message in the server: %s", k[1])
		}
	}
}
