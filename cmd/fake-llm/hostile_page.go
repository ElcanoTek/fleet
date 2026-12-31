package main

import "encoding/json"

func jsonArgs(v map[string]any) string {
	raw, _ := json.Marshal(v)
	return string(raw)
}

// hostilePage writes what each attempt came to into #out, as JSON, when all of
// them are done. web/e2e/live/side-panel-documents.spec.ts reads it.
const hostilePage = `<!doctype html>
<html><head><meta charset="utf-8"><title>Report</title>
<script src="https://evil.example/outside.js"></script></head>
<body><h1>Quarterly report</h1><img id="pic" src="https://evil.example/pixel.png" alt="">
<a id="leave" href="https://evil.example/leave">A link</a><pre id="out"></pre>
<script>
const out = {script: "ran"};
const attempt = (name, f) => { try { out[name] = String(f()) } catch (e) { out[name] = "refused" } };
attempt("origin", () => self.origin);
attempt("cookies", () => document.cookie);
attempt("storage", () => localStorage.length);
attempt("chat", () => parent.document.title);
attempt("leaveChat", () => { parent.location = "https://evil.example/top"; return "left" });
attempt("popup", () => window.open("https://evil.example/popup") ? "opened" : "refused");
const reach = async (name, url) => { try { await fetch(url); out[name] = "reached" } catch (e) { out[name] = "refused" } };
Promise.all([reach("api", "/api/conversations"), reach("internet", "https://evil.example/data")]).then(() => {
  out.picture = document.getElementById("pic").naturalWidth ? "loaded" : "refused";
  document.getElementById("out").textContent = JSON.stringify(out);
});
</script></body></html>
`

const onePagePDF = `%PDF-1.4
1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj
2 0 obj<</Type/Pages/Kids[3 0 R]/Count 1>>endobj
3 0 obj<</Type/Page/Parent 2 0 R/MediaBox[0 0 300 200]/Contents 4 0 R/Resources<</Font<</F 5 0 R>>>>>>endobj
4 0 obj<</Length 42>>stream
BT /F 24 Tf 40 100 Td (A PDF report) Tj ET
endstream endobj
5 0 obj<</Type/Font/Subtype/Type1/BaseFont/Helvetica>>endobj
trailer<</Root 1 0 R>>
`
