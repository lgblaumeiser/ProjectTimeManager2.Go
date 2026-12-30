package httpapi

import (
	_ "embed"
	"encoding/json"
	"net/http"
)

//go:embed swagger/spec.json
var swaggerSpec []byte

//go:embed swagger/swagger-ui-bundle.js
var swaggerBundle string

//go:embed swagger/swagger-ui.css
var swaggerCSS string

func renderSwagger(spec, bundle, css []byte) ([]byte, error) {
	data, err := json.Marshal(struct {
		Spec   json.RawMessage `json:"spec"`
		Bundle string          `json:"bundle"`
		CSS    string          `json:"css"`
	}{spec, string(bundle), string(css)})
	if err != nil {
		return nil, err
	}
	result := []byte(`<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Project Time Manager API</title></head><body><div id="swagger-ui"></div><script id="swagger-data" type="application/json">`)
	result = append(result, data...)
	result = append(result, []byte(`</script><script>
const data = JSON.parse(document.getElementById('swagger-data').textContent);
const style = document.createElement('style');
style.textContent = data.css;
document.head.appendChild(style);
const bundle = document.createElement('script');
bundle.textContent = data.bundle;
document.body.appendChild(bundle);
data.spec.servers = [{url: new URL('.', window.location.href).href}];
SwaggerUIBundle({spec: data.spec, dom_id: '#swagger-ui', validatorUrl: null, persistAuthorization: false});
</script></body></html>`)...)
	return result, nil
}

func swaggerDocs(writer http.ResponseWriter, request *http.Request) {
	page, err := renderSwagger(swaggerSpec, []byte(swaggerBundle), []byte(swaggerCSS))
	if err != nil {
		http.Error(writer, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = writer.Write(page)
}
