package cli

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
	"github.com/mananbatraa/deterministic-sim-tester/viewer"
)

func (a *app) view(args []string) (int, error) {
	fs := a.flags("view", "FILE")
	var limits limitFlags
	limits.registerBudgets(fs)
	out := fs.String("out", "", "write the page to this `file` (default: FILE with .html as its extension)")
	timers := fs.Bool("timers", false, "also show timers that fire")
	hist := fs.String("history", "", "take what the clients did from this `file`, written by -history; only for a trace")
	path, err := parse(fs, args, "file")
	if err != nil {
		return 0, err
	}
	o, err := limits.options()
	if err != nil {
		return 0, err
	}
	if *out == "" {
		*out = strings.TrimSuffix(path, filepath.Ext(path)) + ".html"
	}
	if filepath.Clean(*out) == filepath.Clean(path) {
		return 0, fmt.Errorf("the page would replace %s; use -out", path)
	}
	isTrace, err := looksLikeTrace(path)
	if err != nil {
		return 0, err
	}

	code := ExitPass
	switch {
	case isTrace:
		err = viewTrace(path, *hist, *out, *timers)
	case *hist != "":
		err = errors.New("-history is only for a trace; a run in a file has its own history")
	default:
		code, err = a.repeat(path, o, outputFlags{html: *out, timers: *timers})
	}
	if err != nil {
		return 0, err
	}
	a.printf("wrote %s; open it in a browser\n", *out)
	return code, nil
}

// looksLikeTrace tells a trace, whose first line is a header, from a file for replay.
func looksLikeTrace(path string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }() // it is only read
	line, err := bufio.NewReader(io.LimitReader(f, 1<<10)).ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return false, err
	}
	var header struct {
		Format string `json:"format"`
	}
	return json.Unmarshal(line, &header) == nil && header.Format != "", nil
}

// viewTrace makes a page from a trace alone. Nobody has judged that run, unless the
// trace ends with a failure.
func viewTrace(path, hist, out string, timers bool) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	events, err := trace.Read(bufio.NewReader(f))
	_ = f.Close() // it was only read
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	b := viewer.Builder{Timers: timers}
	for _, e := range events {
		b.Emit(e)
	}
	m, err := b.Finish(nil)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	m.Title = filepath.Base(path)
	if hist != "" {
		data, err := os.ReadFile(hist)
		if err != nil {
			return err
		}
		var h history.History
		if err := json.Unmarshal(data, &h); err != nil {
			return fmt.Errorf("%s: %w", hist, err)
		}
		if err := m.AddHistory(h); err != nil {
			return fmt.Errorf("%s: %w", hist, err)
		}
	}
	return writePage(out, m)
}

func writePage(path string, m *viewer.Model) error {
	return writeFile(path, func(w io.Writer) error {
		buf := bufio.NewWriter(w)
		return errors.Join(viewer.Write(buf, m), buf.Flush())
	})
}
