package admincli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// demo_branding.go is `fleet demo-branding`: Settings → Branding from a shell
// (docs/BRANDING.md, "Demo mode"). It calls the running server's admin routes,
// as `fleet mcp reload` does, so a change is live at once and stored by the
// one process that owns the files. The server does all the checking.

const demoBrandingUsage = `usage:
  fleet demo-branding show  [--json]
  fleet demo-branding set   [--app-name NAME] [--login-title TITLE] [--login-tagline TEXT]
                            [--primary #rrggbb] [--accent #rrggbb] [--light-bg #rrggbb] [--dark-bg #rrggbb]
                            [--spinner ring|halo|pulse|orbit] [--logo PATH | --clear-logo] [--json]
  fleet demo-branding reset [--json]

Rebrands a running demo Fleet (FLEET_DEMO_MODE=true) with no restart. set changes only what you
pass; an empty value ("") goes back to the client bundle's. reset drops everything, logo included.
All take --server <addr> and --admin-key <key> (default FLEET_ORCHESTRATOR_ADDR and ADMIN_API_KEY).`

// demoLogoMaxBytes is the server's cap, checked here so an oversized file is
// refused before it is sent.
const demoLogoMaxBytes = 1 << 20

// demoBrandingFlags maps each `set` flag to its field in the PUT body.
var demoBrandingFlags = []struct{ flag, field, help string }{
	{"app-name", "app_name", "app name (80 characters at most)"},
	{"login-title", "login_title", "sign-in page title (120 characters at most)"},
	{"login-tagline", "login_tagline", "sign-in page tagline (240 characters at most)"},
	{"primary", "primary_color", "primary color, #rrggbb"},
	{"accent", "accent_color", "accent color, #rrggbb"},
	{"light-bg", "light_bg", "light theme background, #rrggbb"},
	{"dark-bg", "dark_bg", "dark theme background, #rrggbb"},
	{"spinner", "spinner_style", "loading spinner: ring, halo, pulse or orbit"},
}

func cmdDemoBranding(argv []string) int {
	if len(argv) == 0 {
		return errf(1, "%s", demoBrandingUsage)
	}
	verb := argv[0]
	switch verb {
	case "show", "set", "reset":
	case "-h", "--help", "help":
		fmt.Println(demoBrandingUsage)
		return 0
	default:
		return errf(1, "%s", demoBrandingUsage)
	}

	fs := flag.NewFlagSet("demo-branding "+verb, flag.ContinueOnError)
	addr := fs.String("server", "", "orchestrator address (default FLEET_ORCHESTRATOR_ADDR or 127.0.0.1:8000)")
	adminKey := fs.String("admin-key", "", "admin API key (default ADMIN_API_KEY env)")
	asJSON := fs.Bool("json", false, "print the resulting state as JSON")
	var logo string
	var clearLogo bool
	if verb == "set" {
		for _, f := range demoBrandingFlags {
			fs.String(f.flag, "", f.help)
		}
		fs.StringVar(&logo, "logo", "", "logo file: PNG, JPEG, WebP or SVG, up to 1 MB")
		fs.BoolVar(&clearLogo, "clear-logo", false, "remove the uploaded logo")
	}
	if err := fs.Parse(argv[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 1
	}
	if fs.NArg() > 0 {
		return errf(1, "unexpected argument %q (quote a value that has spaces)", fs.Arg(0))
	}
	// Only the flags on the command line are sent, so an empty value clears a
	// field and an absent flag leaves it alone.
	given := map[string]string{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = f.Value.String() })
	fields := map[string]string{}
	for _, f := range demoBrandingFlags {
		if v, ok := given[f.flag]; ok {
			fields[f.field] = v
		}
	}
	_, logoGiven := given["logo"]
	switch {
	case verb == "set" && len(fields) == 0 && !logoGiven && !clearLogo:
		return errf(1, "nothing to set\n%s", demoBrandingUsage)
	case logoGiven && clearLogo:
		return errf(1, "pass --logo or --clear-logo, not both")
	}

	c := demoBrandingClient{base: resolveOrchestratorURL(*addr) + "/admin/demo-branding", key: resolveAdminKey(*adminKey)}
	if c.key == "" {
		return errf(1, "admin key required: pass --admin-key or set ADMIN_API_KEY (in the shell or in %s)", serverEnvFile(""))
	}
	var body []byte
	var code int
	switch verb {
	case "show":
		body, code = c.do(http.MethodGet, "", "", nil)
	case "reset":
		body, code = c.do(http.MethodDelete, "", "", nil)
	default:
		body, code = c.set(fields, logo, logoGiven, clearLogo)
	}
	if code != 0 {
		return code
	}
	if *asJSON {
		fmt.Println(strings.TrimSpace(string(body)))
		return 0
	}
	switch verb {
	case "set":
		fmt.Println("Branding updated; the running server uses it now.")
	case "reset":
		fmt.Println("Branding is back to the client bundle's.")
	}
	return printDemoBranding(os.Stdout, body)
}

type demoBrandingClient struct{ base, key string }

// set sends the logo first: it is the part most likely to be refused, and then
// nothing has changed yet.
func (c demoBrandingClient) set(fields map[string]string, logo string, logoGiven, clearLogo bool) (body []byte, code int) {
	switch {
	case logoGiven:
		contentType, form, err := demoLogoForm(logo)
		if err != nil {
			return nil, errf(1, "%v", err)
		}
		if body, code = c.do(http.MethodPost, "/logo", contentType, form); code != 0 {
			return nil, code
		}
	case clearLogo:
		if body, code = c.do(http.MethodDelete, "/logo", "", nil); code != 0 {
			return nil, code
		}
	}
	if len(fields) == 0 {
		return body, 0
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		return nil, errf(1, "encode: %v", err)
	}
	body, code = c.do(http.MethodPut, "", "application/json", raw)
	if code != 0 && (logoGiven || clearLogo) {
		fmt.Fprintln(os.Stderr, "note: the logo change was applied; the other settings were not")
	}
	return body, code
}

func demoLogoForm(path string) (contentType string, form []byte, err error) {
	f, err := os.Open(path) //nolint:gosec // G304: the operator's own --logo argument
	if err != nil {
		return "", nil, fmt.Errorf("read logo: %w", err)
	}
	defer func() { _ = f.Close() }()
	data, err := io.ReadAll(io.LimitReader(f, demoLogoMaxBytes+1))
	if err != nil {
		return "", nil, fmt.Errorf("read logo: %w", err)
	}
	if len(data) > demoLogoMaxBytes {
		return "", nil, fmt.Errorf("%s is larger than 1 MB", path)
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	part, err := mw.CreateFormFile("file", filepath.Base(path))
	if err != nil {
		return "", nil, err
	}
	if _, err := part.Write(data); err != nil {
		return "", nil, err
	}
	if err := mw.Close(); err != nil {
		return "", nil, err
	}
	return mw.FormDataContentType(), buf.Bytes(), nil
}

// do makes one call. A failure is printed, and its exit code returned: 1 for a
// value the server refused, 4 for a server not in demo mode, 5 for the rest.
func (c demoBrandingClient) do(method, path, contentType string, payload []byte) ([]byte, int) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	url := c.base + path
	req, err := http.NewRequestWithContext(ctx, method, url, bytes.NewReader(payload))
	if err != nil {
		return nil, errf(1, "build request: %v", err)
	}
	req.Header.Set("X-API-Key", c.key)
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, errf(5, "%s %s: %v (is the server running?)", method, url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, errf(5, "%s %s: %v", method, url, err)
	}
	text := strings.TrimSpace(string(body))
	switch resp.StatusCode {
	case http.StatusOK:
		return body, 0
	case http.StatusNotFound:
		return nil, errf(4, "this Fleet is not in demo mode, so its branding is the client bundle's. On a dedicated demo box, set FLEET_DEMO_MODE=true in %s and run `fleet restart`", serverEnvFile(""))
	case http.StatusBadRequest, http.StatusRequestEntityTooLarge:
		return nil, errf(1, "%s", text)
	default:
		return nil, errf(5, "%s %s failed (%s): %s", method, url, resp.Status, text)
	}
}

// printDemoBranding lists every setting, marking those that come from the
// bundle.
func printDemoBranding(w io.Writer, body []byte) int {
	var st struct {
		Overrides map[string]string `json:"overrides"`
		Defaults  map[string]string `json:"defaults"`
		HasLogo   bool              `json:"has_logo"`
		Revision  int64             `json:"revision"`
	}
	if err := json.Unmarshal(body, &st); err != nil {
		return errf(5, "decode demo branding: %v", err)
	}
	for _, f := range demoBrandingFlags {
		v := st.Overrides[f.field]
		if v == "" {
			if v = st.Defaults[f.field]; v != "" {
				v += "  "
			}
			v += "(default)"
		}
		fmt.Fprintf(w, "  %-14s %s\n", f.flag, v)
	}
	logo := "(default)"
	if st.HasLogo {
		logo = "uploaded"
	}
	fmt.Fprintf(w, "  %-14s %s\n  %-14s %d\n", "logo", logo, "revision", st.Revision)
	return 0
}
