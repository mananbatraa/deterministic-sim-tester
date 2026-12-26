package viewer

import (
	"embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
)

//go:embed assets/page.html assets/style.css assets/layout.js assets/app.js
var assets embed.FS

var page = template.Must(template.ParseFS(assets, "assets/page.html"))

// Write writes a page that shows the model. It is complete in itself: it can be
// opened from a disk, sent to somebody, or kept with a bug report. Text from the
// run is never treated as HTML, and the page cannot load anything.
func Write(w io.Writer, m *Model) error {
	// json.Marshal escapes "<", ">" and "&", so that no text can end the element
	// that the data is in.
	data, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("viewer: encode: %w", err)
	}
	// Modules cannot import each other inside of one file. An import map with data
	// URLs lets them stay as they are, and Node.js finds the same names in
	// package.json.
	imports, err := json.Marshal(map[string]any{"imports": map[string]string{
		"#layout": "data:text/javascript;base64," + base64.StdEncoding.EncodeToString(asset("layout.js")),
	}})
	if err != nil {
		return fmt.Errorf("viewer: encode: %w", err)
	}
	title := m.Title
	if title == "" {
		title = "trace"
	}
	err = page.Execute(w, map[string]any{
		"Title":   title,
		"Style":   template.CSS(asset("style.css")), //nolint:gosec // our own file
		"Imports": raw("importmap", imports),
		"Data":    raw("application/json", data),
		"Script":  raw("module", asset("app.js")),
	})
	if err != nil {
		return fmt.Errorf("viewer: write: %w", err)
	}
	return nil
}

// raw returns a script element with exactly this content, which must not contain
// "</script" or "<!--".
func raw(kind string, content []byte) template.HTML {
	return template.HTML(`<script type="` + kind + `">` + string(content) + `</script>`) //nolint:gosec // see above
}

func asset(name string) []byte {
	data, err := assets.ReadFile("assets/" + name)
	if err != nil {
		panic(err) // it is part of the program
	}
	return data
}
