package httpapi

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSwaggerSafeEmbedding(t *testing.T) {
	spec := []byte(`{"title":"</script><script>window.injected=true</script>& café"}`)
	html, err := renderSwagger(spec, []byte("bundle"), []byte("style"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(html), "</script><script>window.injected") {
		t.Fatal("specification can escape its script element")
	}
	const start = `<script id="swagger-data" type="application/json">`
	parts := strings.SplitN(string(html), start, 2)
	if len(parts) != 2 {
		t.Fatal("missing data block")
	}
	data := strings.SplitN(parts[1], "</script>", 2)[0]
	var result struct{ Spec json.RawMessage }
	if err := json.Unmarshal([]byte(data), &result); err != nil {
		t.Fatal(err)
	}
	var got, want any
	if json.Unmarshal(result.Spec, &got) != nil || json.Unmarshal(spec, &want) != nil {
		t.Fatal("invalid specification JSON")
	}
	if got.(map[string]any)["title"] != want.(map[string]any)["title"] {
		t.Fatalf("specification changed: %s", result.Spec)
	}
}
