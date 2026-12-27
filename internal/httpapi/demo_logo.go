package httpapi

// demo_logo.go decides whether an uploaded demo logo is an image fleet will
// serve. The type comes from the bytes, never from the file's name or the
// browser's Content-Type.
//
// Unlike a bundle's logo, this file comes from a member, and everyone on the
// box is served it, the sign-in page included. It is shown in an <img> and
// served under brandImageCSP, where an SVG cannot run script anyway; refusing
// an active one here means that guarantee does not rest on those alone.

import (
	"bytes"
	"encoding/xml"
	"errors"
	"image"
	_ "image/jpeg" // image.DecodeConfig
	_ "image/png"  // image.DecodeConfig
	"io"
	"regexp"
	"strings"
	"unicode"
)

// demoLogoTypes are the stored extensions and the type each is served as.
var demoLogoTypes = map[string]string{
	"png":  "image/png",
	"jpg":  "image/jpeg",
	"webp": "image/webp",
	"svg":  "image/svg+xml",
}

// checkDemoLogo returns the extension data is stored under.
func checkDemoLogo(data []byte) (string, error) {
	if cfg, format, err := image.DecodeConfig(bytes.NewReader(data)); err == nil && cfg.Width > 0 && cfg.Height > 0 {
		switch format {
		case "png":
			return "png", nil
		case "jpeg":
			return "jpg", nil
		}
	}
	if isWebP(data) {
		return "webp", nil
	}
	if err := checkDemoSVG(data); err != nil {
		return "", err
	}
	return "svg", nil
}

// isWebP checks the RIFF container and its first chunk; the standard library
// has no WebP decoder.
func isWebP(data []byte) bool {
	if len(data) < 20 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return false
	}
	switch string(data[12:16]) {
	case "VP8 ", "VP8L", "VP8X":
		return true
	}
	return false
}

var (
	svgActiveElements = map[string]bool{
		"script": true, "foreignobject": true, "iframe": true, "object": true, "embed": true,
		"handler": true, "listener": true,
	}
	svgActiveSchemes = []string{"javascript:", "vbscript:", "data:text/html"}
	// A stylesheet that loads something: an @import, or a url() that is
	// neither a #fragment nor an inline data: URI.
	svgStyleImport = regexp.MustCompile(`@import`)
	svgStyleURL    = regexp.MustCompile(`url\(["']?([^"')]*)`)
	svgInlineImage = regexp.MustCompile(`^data:image/(?:png|jpe?g|gif|webp)[;,]`)
)

// checkDemoSVG accepts a well-formed SVG that is only a drawing. It walks the
// parsed document, so entities ("java&#115;cript:") and namespace prefixes
// (<svg:script>) are seen as the browser sees them.
func checkDemoSVG(data []byte) error {
	dec := xml.NewDecoder(bytes.NewReader(bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))))
	rooted := false
	inStyle := 0
	var style strings.Builder
	for {
		tok, err := dec.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return errDemoLogoType
		}
		switch t := tok.(type) {
		case xml.StartElement:
			name := strings.ToLower(t.Name.Local)
			if !rooted {
				if name != "svg" {
					return errDemoLogoType
				}
				rooted = true
			}
			if svgActiveElements[name] || !svgAttrsInert(t.Attr) {
				return errDemoLogoUnsafe
			}
			if name == "style" {
				inStyle++
			}
		case xml.EndElement:
			if strings.EqualFold(t.Name.Local, "style") {
				inStyle--
			}
		case xml.CharData:
			if inStyle > 0 {
				style.Write(t)
			}
		case xml.Directive:
			// A plain DOCTYPE is common in exported files; one that declares
			// entities can hide text from this check.
			if bytes.Contains(bytes.ToUpper(t), []byte("<!")) || bytes.ContainsRune(t, '[') {
				return errDemoLogoUnsafe
			}
		case xml.ProcInst:
			// <?xml-stylesheet href=…?> loads another file.
			if !strings.EqualFold(t.Target, "xml") {
				return errDemoLogoUnsafe
			}
		}
	}
	if !rooted {
		return errDemoLogoType
	}
	if !svgStyleInert(style.String()) {
		return errDemoLogoUnsafe
	}
	return nil
}

// svgAttrsInert reports whether an element's attributes run nothing and load
// nothing from elsewhere.
func svgAttrsInert(attrs []xml.Attr) bool {
	for _, a := range attrs {
		name, value := strings.ToLower(a.Name.Local), squash(a.Value)
		// No SVG attribute but an event handler starts with "on".
		if strings.HasPrefix(name, "on") || containsAny(value, svgActiveSchemes) {
			return false
		}
		// xmlns and xmlns:* hold addresses that are names, not links.
		if name == "xmlns" || a.Name.Space == "xmlns" {
			continue
		}
		switch name {
		case "href", "src":
			if value != "" && !strings.HasPrefix(value, "#") && !svgInlineImage.MatchString(value) {
				return false
			}
		case "attributename":
			// <set>/<animate> could point a link somewhere, or add a handler,
			// after this check.
			if strings.HasSuffix(value, "href") || strings.HasPrefix(value, "on") {
				return false
			}
		default:
			// A namespaced attribute here is an editor's own note
			// (inkscape:export-filename), which no browser styles with.
			if a.Name.Space == "" && !svgStyleInert(value) {
				return false
			}
		}
	}
	return true
}

// svgStyleInert reports whether CSS (a <style>, a style attribute or a
// presentation attribute such as fill) loads nothing from elsewhere.
func svgStyleInert(css string) bool {
	css = squash(css)
	if svgStyleImport.MatchString(css) || containsAny(css, svgActiveSchemes) {
		return false
	}
	// A CSS escape can spell url( or @import another way.
	if strings.Contains(css, `\`) && (strings.Contains(css, "(") || strings.Contains(css, "@")) {
		return false
	}
	for _, m := range svgStyleURL.FindAllStringSubmatch(css, -1) {
		if !strings.HasPrefix(m[1], "#") && !strings.HasPrefix(m[1], "data:") {
			return false
		}
	}
	return true
}

// squash lowercases s and drops the whitespace and control characters a
// browser ignores inside a URL scheme ("java\nscript:").
func squash(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return -1
		}
		return unicode.ToLower(r)
	}, s)
}

func containsAny(s string, subs []string) bool {
	for _, sub := range subs {
		if strings.Contains(s, sub) {
			return true
		}
	}
	return false
}
