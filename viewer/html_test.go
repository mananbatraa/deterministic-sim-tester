package viewer

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"

	"github.com/mananbatraa/deterministic-sim-tester/target"
	"github.com/mananbatraa/deterministic-sim-tester/targets/abd"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

func render(t *testing.T, m *Model) string {
	t.Helper()
	var b bytes.Buffer
	if err := Write(&b, m); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func script(t *testing.T, page, kind string) string {
	t.Helper()
	found := regexp.MustCompile(`(?s)<script type="`+kind+`">(.*?)</script>`).FindAllStringSubmatch(page, -1)
	if len(found) != 1 {
		t.Fatalf("there are %d scripts of type %s, want 1", len(found), kind)
	}
	return found[0][1]
}

func TestPageIsComplete(t *testing.T) {
	_, _, m := run(t, abd.Target(), target.Spec{Seed: 2, Bug: "no-write-back"})
	page := render(t, m)
	var back Model
	if err := json.Unmarshal([]byte(script(t, page, "application/json")), &back); err != nil {
		t.Fatal(err)
	}
	if got := render(t, &back); got != page {
		t.Error("the model in the page is not the one that was written")
	}
	if script(t, page, "module") != string(asset("app.js")) {
		t.Error("app.js has changed on the way")
	}
	var imports struct{ Imports map[string]string }
	if err := json.Unmarshal([]byte(script(t, page, "importmap")), &imports); err != nil {
		t.Fatal(err)
	}
	code, ok := strings.CutPrefix(imports.Imports["#layout"], "data:text/javascript;base64,")
	if data, err := base64.StdEncoding.DecodeString(code); !ok || err != nil || !bytes.Equal(data, asset("layout.js")) {
		t.Errorf("layout.js cannot be imported: %v", err)
	}
	for _, bad := range []string{"src=", "href=", "http://", "https://", "ZgotmplZ"} {
		if strings.Contains(strings.Replace(page, script(t, page, "application/json"), "", 1), bad) {
			t.Errorf("the page contains %q", bad)
		}
	}
}

func TestSameRunSamePage(t *testing.T) {
	var pages []string
	for _, seed := range []uint64{2, 2, 3} {
		_, _, m := run(t, abd.Target(), target.Spec{Seed: seed})
		pages = append(pages, render(t, m))
	}
	if pages[0] != pages[1] {
		t.Error("the same seed gives two pages")
	}
	if pages[0] == pages[2] {
		t.Error("two seeds give the same page")
	}
}

// The text in a trace comes from the system under test, which can say anything.
func TestTextCannotBecomeCode(t *testing.T) {
	evil := `</script><script>alert(1)</script><!--<script>` + "\u2028"
	m := mustBuild(t, boot(0, 0, evil), trace.Event{At: 1, Kind: trace.KindLog, Node: 0, Peer: none, Detail: evil})
	m.Title = "</title>" + evil
	page := render(t, m)
	if strings.Contains(page, "<script>") || strings.Contains(page, "<!--") {
		t.Error("text from the trace has become part of the page")
	}
	var back Model
	if err := json.Unmarshal([]byte(script(t, page, "application/json")), &back); err != nil {
		t.Fatal(err)
	}
	if back.Marks[1].Detail != evil || back.Nodes[0].Name != evil {
		t.Errorf("the text has changed: %q", back.Marks[1].Detail)
	}
	for _, name := range []string{"app.js", "layout.js"} {
		if code := string(asset(name)); strings.Contains(code, "</script") || strings.Contains(code, "<!--") || strings.Contains(code, "innerHTML") {
			t.Errorf("%s contains text that must not be there", name)
		}
	}
}

type full struct{}

func (full) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestWriteError(t *testing.T) {
	if err := Write(full{}, mustBuild(t)); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Errorf("error is %v", err)
	}
}
