package seba

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestDiagramHTMLKeepsInputInertAndLocal(t *testing.T) {
	title := `<img src=x onerror="window.BAD_TITLE=1">`
	source := `graph TD\n A["</ScRiPt><script>window.BAD_SOURCE=1</script>𓆄"]`
	path := filepath.Join(t.TempDir(), "diagram.html")
	if err := RenderDiagramsHTML([]*DiagramResult{{Type: DiagramHierarchy, Title: title, Mermaid: source}}, path); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	page := string(raw)
	if strings.Contains(page, title) || strings.Contains(page, source) {
		t.Fatal("untrusted input reached HTML unescaped")
	}
	if !strings.Contains(page, "&lt;img src=x") {
		t.Fatal("title was not escaped")
	}
	pattern := regexp.MustCompile(`<script type="application/octet-stream" id="mmd-src-0">([^<]*)</script>`)
	match := pattern.FindStringSubmatch(page)
	if len(match) != 2 {
		t.Fatal("missing encoded diagram")
	}
	decoded, err := base64.StdEncoding.DecodeString(match[1])
	if err != nil || string(decoded) != source {
		t.Fatalf("diagram round trip failed: %v", err)
	}
	if strings.Contains(page, `<script src="https://`) || strings.Contains(page, `<link href="https://`) {
		t.Fatal("viewer loads external assets")
	}
	for _, required := range []string{"Third-party notices", "Mermaid 11.17.2", "path-browserify", "Content-Security-Policy", "connect-src 'none'", "securityLevel: 'strict'", "message.textContent", "'sha256-" + cspScriptHash(bundledMermaid) + "'"} {
		if !strings.Contains(page, required) {
			t.Fatalf("missing %q", required)
		}
	}
}
