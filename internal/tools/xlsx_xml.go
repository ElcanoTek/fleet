package tools

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The XML half of xlsx_workbook. Every read goes through encoding/xml, and
// every edit is a splice: the decoder says at which byte an element starts and
// ends, and only those bytes are replaced. Nothing is re-serialized, so the
// rest of the part (styles, formulas, extension lists, namespace prefixes,
// whitespace) stays byte for byte what it was. Patterns over raw XML did
// neither: a self-closing <c/> ran into the next cell, and a "$1" in a value
// was expanded as a capture group.

const (
	xlsxWorkbookPart = "xl/workbook.xml"
	xlsxMaxRow       = 1048576
	xlsxMaxColumn    = 16384 // XFD
)

// xlsxRelationshipNS are the namespaces of a sheet's r:id attribute
// (transitional and strict OOXML).
var xlsxRelationshipNS = []string{
	"http://schemas.openxmlformats.org/officeDocument/2006/relationships",
	"http://purl.oclc.org/ooxml/officeDocument/relationships",
}

// walkXML calls visit for every token of data with the byte range it was read
// from. A self-closing element is a start token holding the whole tag, then an
// end token with an empty range. visit returning io.EOF stops the walk early.
func walkXML(data []byte, visit func(tok xml.Token, start, end int) error) error {
	d := xml.NewDecoder(bytes.NewReader(data))
	for {
		start := int(d.InputOffset())
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := visit(tok, start, int(d.InputOffset())); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

// xmlAttr returns the un-namespaced attribute name of an element.
func xmlAttr(el xml.StartElement, name string) (string, bool) {
	for _, a := range el.Attr {
		if a.Name.Space == "" && a.Name.Local == name {
			return a.Value, true
		}
	}
	return "", false
}

// xmlSplice is one replacement of data[start:end].
type xmlSplice struct {
	start, end int
	text       string
}

// spliceXML applies non-overlapping splices, given in document order.
func spliceXML(data []byte, edits ...xmlSplice) []byte {
	var out bytes.Buffer
	at := 0
	for _, e := range edits {
		out.Write(data[at:e.start])
		out.WriteString(e.text)
		at = e.end
	}
	out.Write(data[at:])
	return out.Bytes()
}

// tagName is the name of a start tag as written, prefix included ("x:row").
func tagName(tag []byte) string {
	name := bytes.TrimPrefix(tag, []byte("<"))
	if i := bytes.IndexAny(name, " \t\r\n/>"); i >= 0 {
		name = name[:i]
	}
	return string(name)
}

// siblingTag names a new element with the prefix that tag uses.
func siblingTag(tag []byte, local string) string {
	if prefix, _, ok := strings.Cut(tagName(tag), ":"); ok {
		return prefix + ":" + local
	}
	return local
}

// xmlAttrValueSpan returns the byte range, inside a start tag the decoder has
// already accepted, of an attribute's raw value (without its quotes).
func xmlAttrValueSpan(tag []byte, name string) (start, end int, ok bool) {
	i := 1 + len(tagName(tag))
	for i < len(tag) {
		eq := bytes.IndexByte(tag[i:], '=')
		if eq < 0 {
			return 0, 0, false
		}
		attr := string(bytes.TrimSpace(tag[i : i+eq]))
		i += eq + 1
		for i < len(tag) && tag[i] != '"' && tag[i] != '\'' {
			i++
		}
		if i >= len(tag) {
			return 0, 0, false
		}
		n := bytes.IndexByte(tag[i+1:], tag[i])
		if n < 0 {
			return 0, 0, false
		}
		if attr == name {
			return i + 1, i + 1 + n, true
		}
		i += n + 2
	}
	return 0, 0, false
}

// escapeXML escapes s for element text or a quoted attribute value.
func escapeXML(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s)) // a bytes.Buffer never fails to write
	return b.String()
}

func inspectXLSX(pkg *xlsxPackage) (string, error) {
	workbook := pkg.files[xlsxWorkbookPart]
	if len(workbook) == 0 {
		return "", fmt.Errorf("missing %s", xlsxWorkbookPart)
	}
	sheets, err := xlsxSheets(workbook)
	names := make([]string, 0, len(sheets))
	for _, s := range sheets {
		names = append(names, s.Name)
	}
	formulaCells, cachedFormulaCells := 0, 0
	invalid := []string{}
	for name, data := range pkg.files {
		if !strings.HasPrefix(name, "xl/worksheets/") || !strings.HasSuffix(name, ".xml") {
			continue
		}
		formulas, cached, err := countXLSXFormulas(data)
		if err != nil {
			invalid = append(invalid, name)
			continue
		}
		formulaCells += formulas
		cachedFormulaCells += cached
	}
	res := map[string]any{
		"status":               "success",
		"workbook_xml_valid":   err == nil,
		"sheet_names":          names,
		"formula_cells":        formulaCells,
		"cached_formula_cells": cachedFormulaCells,
		"has_metadata_part":    pkg.files["xl/metadata.xml"] != nil,
		"has_calc_chain":       pkg.files["xl/calcChain.xml"] != nil,
	}
	if len(invalid) > 0 {
		// Their formulas are not in the counts above.
		slices.Sort(invalid)
		res["invalid_worksheet_parts"] = invalid
	}
	b, _ := json.MarshalIndent(res, "", "  ")
	return string(b), nil
}

// countXLSXFormulas counts a worksheet's formula cells, and those that carry a
// cached value.
func countXLSXFormulas(data []byte) (formulas, cached int, err error) {
	inCell, hasFormula, hasValue := false, false, false
	err = walkXML(data, func(tok xml.Token, _, _ int) error {
		switch t := tok.(type) {
		case xml.StartElement:
			switch {
			case t.Name.Local == "c":
				inCell, hasFormula, hasValue = true, false, false
			case inCell && t.Name.Local == "f":
				hasFormula = true
			case inCell && t.Name.Local == "v":
				hasValue = true
			}
		case xml.EndElement:
			if t.Name.Local != "c" || !inCell {
				return nil
			}
			inCell = false
			if hasFormula {
				formulas++
				if hasValue {
					cached++
				}
			}
		}
		return nil
	})
	return formulas, cached, err
}

type xlsxSheet struct{ Name, RelID string }

// xlsxSheets lists the workbook's sheets in order. On malformed XML it returns
// the sheets read before the error, with the error.
func xlsxSheets(workbook []byte) ([]xlsxSheet, error) {
	var out []xlsxSheet
	err := walkXML(workbook, func(tok xml.Token, _, _ int) error {
		el, ok := tok.(xml.StartElement)
		if !ok || el.Name.Local != "sheet" {
			return nil
		}
		name, ok := xmlAttr(el, "name")
		if !ok {
			return nil
		}
		s := xlsxSheet{Name: name}
		for _, a := range el.Attr {
			if a.Name.Local == "id" && slices.Contains(xlsxRelationshipNS, a.Name.Space) {
				s.RelID = a.Value
			}
		}
		out = append(out, s)
		return nil
	})
	return out, err
}

func renameXLSXSheet(pkg *xlsxPackage, oldName, newName string) error {
	wb := pkg.files[xlsxWorkbookPart]
	var edits []xmlSplice
	found, inDefinedName := false, false
	err := walkXML(wb, func(tok xml.Token, start, end int) error {
		switch t := tok.(type) {
		case xml.StartElement:
			inDefinedName = t.Name.Local == "definedName"
			if name, _ := xmlAttr(t, "name"); found || t.Name.Local != "sheet" || name != oldName {
				return nil
			}
			from, to, ok := xmlAttrValueSpan(wb[start:end], "name")
			if !ok {
				return fmt.Errorf("sheet %q: cannot locate its name attribute", oldName)
			}
			found = true
			edits = append(edits, xmlSplice{start + from, start + to, escapeXML(newName)})
		case xml.EndElement:
			inDefinedName = false
		case xml.CharData:
			if !inDefinedName {
				return nil
			}
			ref := string(t)
			if next := renameSheetRefs(ref, oldName, newName); next != ref {
				edits = append(edits, xmlSplice{start, end, escapeXML(next)})
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("parse %s: %w", xlsxWorkbookPart, err)
	}
	if !found {
		return fmt.Errorf("sheet %q not found", oldName)
	}
	pkg.files[xlsxWorkbookPart] = spliceXML(wb, edits...)
	if app, ok := pkg.files["docProps/app.xml"]; ok {
		pkg.files["docProps/app.xml"] = bytes.ReplaceAll(app, []byte(">"+escapeXML(oldName)+"<"), []byte(">"+escapeXML(newName)+"<"))
	}
	return nil
}

// renameSheetRefs rewrites the references to a sheet in a defined name's
// formula, quoted ('Old name'!A1) or bare (Old!A1). The new name is always
// quoted, which is valid whatever it contains. The formula is scanned token by
// token, because a sheet's name inside a string literal ("Old!") is text, one
// inside brackets is a table's column header (Table1[[Old!Amount]]) or part of
// a workbook's file name, and a double quote inside a quoted sheet name does
// not open a string.
func renameSheetRefs(formula, oldName, newName string) string {
	quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "''") + "'!" }
	oldQuoted, oldBare, renamed := quote(oldName), oldName+"!", quote(newName)
	var out strings.Builder
	prev := rune(0) // the character before rest
	for rest := formula; rest != ""; {
		n, text := 0, ""
		switch {
		case rest[0] == '"':
			n = quotedLen(rest)
		case rest[0] == '[':
			n = bracketedLen(rest)
		case rest[0] == '\'':
			n = quotedLen(rest)
			if strings.HasPrefix(rest[n:], "!") {
				n++
			}
			if rest[:n] == oldQuoted {
				text = renamed
			}
		// "Old!" ending a longer name (MyOld!, [1]Old!) is another sheet.
		case strings.HasPrefix(rest, oldBare) && !unicode.IsLetter(prev) && !unicode.IsDigit(prev) && !strings.ContainsRune("_.]", prev):
			n, text = len(oldBare), renamed
		default:
			_, n = utf8.DecodeRuneInString(rest)
		}
		if text == "" {
			text = rest[:n]
		}
		out.WriteString(text)
		prev, _ = utf8.DecodeLastRuneInString(rest[:n])
		rest = rest[n:]
	}
	return out.String()
}

// quotedLen is the length of the quoted run s opens with, both quotes included.
// Inside it a doubled quote stands for one; an unclosed run goes to the end.
func quotedLen(s string) int {
	for i := 1; i < len(s); i++ {
		if s[i] != s[0] {
			continue
		}
		if i+1 < len(s) && s[i+1] == s[0] {
			i++
			continue
		}
		return i + 1
	}
	return len(s)
}

// bracketedLen is the length of the bracketed run s opens with, nested brackets
// included. In a structured reference an apostrophe escapes the character after
// it ('[ '] '# ”), so an escaped bracket does not count; an unclosed run goes
// to the end.
func bracketedLen(s string) int {
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\'':
			i++
		case '[':
			depth++
		case ']':
			if depth--; depth == 0 {
				return i + 1
			}
		}
	}
	return len(s)
}

var xlsxCellRefRe = regexp.MustCompile(`^([A-Z]{1,3})([1-9][0-9]{0,6})$`)

// parseXLSXCell splits a coordinate such as "C12" into 1-based row and column.
func parseXLSXCell(ref string) (row, col int, ok bool) {
	m := xlsxCellRefRe.FindStringSubmatch(ref)
	if m == nil {
		return 0, 0, false
	}
	for _, r := range m[1] {
		col = col*26 + int(r-'A') + 1
	}
	row, _ = strconv.Atoi(m[2])
	return row, col, row <= xlsxMaxRow && col <= xlsxMaxColumn
}

// xlsxCellEdit finds where one cell goes in a worksheet: the span of the cell
// that is there, else the place that keeps rows and cells in order.
type xlsxCellEdit struct {
	row, col int
	depth    int
	ns       string // the worksheet's namespace

	sheetData, rowEl, cellEl *xmlOpenElement
	curRow, curCol           int // positions, counted when r is omitted

	insertAt    int // before the first later cell or row; -1 = none yet
	style       string
	anchorsMore bool // its formula fills other cells too
	splice      *xmlSplice
}

type xmlOpenElement struct {
	start, end int // of the start tag
	depth      int
	target     bool
}

func setXLSXCell(pkg *xlsxPackage, sheetName, cell, value string) error {
	sheetPath, err := xlsxWorksheetPath(pkg, sheetName)
	if err != nil {
		return err
	}
	cell = strings.ToUpper(strings.TrimSpace(cell))
	row, col, ok := parseXLSXCell(cell)
	if !ok {
		return fmt.Errorf("invalid cell coordinate %q", cell)
	}
	data := pkg.files[sheetPath]
	e := &xlsxCellEdit{row: row, col: col, insertAt: -1}
	if err := walkXML(data, func(tok xml.Token, start, end int) error {
		return e.visit(data, tok, start, end, cell, value)
	}); err != nil {
		return fmt.Errorf("worksheet %q: %w", sheetName, err)
	}
	if e.splice == nil {
		return fmt.Errorf("worksheet %q has no sheetData", sheetName)
	}
	pkg.files[sheetPath] = spliceXML(data, *e.splice)
	return nil
}

func (e *xlsxCellEdit) visit(data []byte, tok xml.Token, start, end int, cell, value string) error {
	switch t := tok.(type) {
	case xml.StartElement:
		e.depth++
		return e.open(t, start, end)
	case xml.EndElement:
		e.close(data, start, end, cell, value)
		e.depth--
		if e.anchorsMore && e.splice != nil {
			return fmt.Errorf("cell %s holds a shared or array formula that fills other cells too; overwriting it would break them. Edit a cell outside that range", cell)
		}
	}
	return nil
}

func (e *xlsxCellEdit) open(t xml.StartElement, start, end int) error {
	if e.depth == 1 {
		e.ns = t.Name.Space
	}
	if e.splice != nil || t.Name.Space != e.ns {
		return nil
	}
	el := &xmlOpenElement{start: start, end: end, depth: e.depth}
	switch {
	case e.sheetData == nil:
		if e.depth == 2 && t.Name.Local == "sheetData" {
			e.sheetData = el
		}
	case e.rowEl == nil:
		if e.depth != e.sheetData.depth+1 || t.Name.Local != "row" {
			return nil
		}
		// r is optional: a row without one follows the row before it.
		e.curRow++
		if r, ok := xmlAttr(t, "r"); ok {
			n, err := strconv.Atoi(strings.TrimSpace(r))
			if err != nil {
				return fmt.Errorf("row number %q is not a number", r)
			}
			e.curRow = n
		}
		e.curCol = 0
		el.target = e.curRow == e.row
		if el.target {
			e.insertAt = -1 // now a position among this row's cells
		} else if e.curRow > e.row && e.insertAt < 0 {
			e.insertAt = start
		}
		e.rowEl = el
	case e.cellEl == nil:
		if e.depth != e.rowEl.depth+1 || t.Name.Local != "c" || !e.rowEl.target {
			return nil
		}
		e.curCol++
		if r, ok := xmlAttr(t, "r"); ok {
			_, col, valid := parseXLSXCell(strings.ToUpper(strings.TrimSpace(r)))
			if !valid {
				return fmt.Errorf("cell coordinate %q is not valid", r)
			}
			e.curCol = col
		}
		el.target = e.curCol == e.col
		if el.target {
			e.style, _ = xmlAttr(t, "s")
		} else if e.curCol > e.col && e.insertAt < 0 {
			e.insertAt = start
		}
		e.cellEl = el
	default:
		if e.cellEl.target && t.Name.Local == "f" {
			// ref is on the formula's anchor cell only; a range means other
			// cells take their formula or value from this one.
			ref, _ := xmlAttr(t, "ref")
			from, to, isRange := strings.Cut(ref, ":")
			e.anchorsMore = isRange && from != to
		}
	}
	return nil
}

func (e *xlsxCellEdit) close(data []byte, start, end int, cell, value string) {
	if e.splice != nil {
		return
	}
	switch {
	case e.cellEl != nil && e.depth == e.cellEl.depth:
		if e.cellEl.target {
			e.splice = &xmlSplice{e.cellEl.start, end, e.cellXML(data, cell, value)}
		}
		e.cellEl = nil
	case e.rowEl != nil && e.depth == e.rowEl.depth:
		if e.rowEl.target {
			e.splice = e.insertion(data, *e.rowEl, start, e.cellXML(data, cell, value))
		}
		e.rowEl = nil
	case e.sheetData != nil && e.depth == e.sheetData.depth:
		tag := siblingTag(data[e.sheetData.start:e.sheetData.end], "row")
		row := fmt.Sprintf(`<%s r="%d">%s</%s>`, tag, e.row, e.cellXML(data, cell, value), tag)
		e.splice = e.insertion(data, *e.sheetData, start, row)
	}
}

// insertion adds a child to parent, whose end tag starts at closeAt: before the
// first later sibling, else last. A self-closing parent is opened up.
func (e *xlsxCellEdit) insertion(data []byte, parent xmlOpenElement, closeAt int, child string) *xmlSplice {
	tag := data[parent.start:parent.end]
	if open, ok := bytes.CutSuffix(tag, []byte("/>")); ok {
		at := parent.start + len(open)
		return &xmlSplice{at, parent.end, ">" + child + "</" + tagName(tag) + ">"}
	}
	at := closeAt
	if e.insertAt >= 0 {
		at = e.insertAt
	}
	return &xmlSplice{at, at, child}
}

// cellXML is the text cell that is written. It keeps the style of the cell it
// replaces, and nothing else: type, formula and value metadata described the
// old content.
func (e *xlsxCellEdit) cellXML(data []byte, cell, value string) string {
	name := func(local string) string {
		return siblingTag(data[e.sheetData.start:e.sheetData.end], local)
	}
	style, space := "", ""
	if e.style != "" {
		style = ` s="` + escapeXML(e.style) + `"`
	}
	if strings.TrimSpace(value) != value {
		space = ` xml:space="preserve"`
	}
	return fmt.Sprintf(`<%[1]s r="%[4]s"%[5]s t="inlineStr"><%[2]s><%[3]s%[6]s>%[7]s</%[3]s></%[2]s></%[1]s>`,
		name("c"), name("is"), name("t"), cell, style, space, escapeXML(value))
}

func xlsxWorksheetPath(pkg *xlsxPackage, sheetName string) (string, error) {
	sheets, err := xlsxSheets(pkg.files[xlsxWorkbookPart])
	if err != nil {
		return "", fmt.Errorf("parse %s: %w", xlsxWorkbookPart, err)
	}
	i := slices.IndexFunc(sheets, func(s xlsxSheet) bool { return s.Name == sheetName })
	if i < 0 {
		return "", fmt.Errorf("sheet %q not found", sheetName)
	}
	target, err := xlsxRelationshipTarget(pkg, xlsxWorkbookPart, sheets[i].RelID)
	if err != nil {
		return "", fmt.Errorf("sheet %q: %w", sheetName, err)
	}
	if pkg.files[target] == nil {
		return "", fmt.Errorf("worksheet part %q not found", target)
	}
	return target, nil
}

// xlsxRelationshipTarget resolves a relationship of the package part owner to
// the name of the part it points at.
func xlsxRelationshipTarget(pkg *xlsxPackage, owner, relID string) (string, error) {
	relsPart := path.Join(path.Dir(owner), "_rels", path.Base(owner)+".rels")
	var rels struct {
		Relationships []struct {
			ID         string `xml:"Id,attr"`
			Target     string `xml:"Target,attr"`
			TargetMode string `xml:"TargetMode,attr"`
		} `xml:"Relationship"`
	}
	if err := xml.Unmarshal(pkg.files[relsPart], &rels); err != nil {
		return "", fmt.Errorf("parse %s: %w", relsPart, err)
	}
	for _, r := range rels.Relationships {
		if relID == "" || r.ID != relID {
			continue
		}
		if strings.EqualFold(r.TargetMode, "External") {
			return "", fmt.Errorf("relationship %q points outside the workbook", relID)
		}
		return resolveXLSXTarget(owner, r.Target)
	}
	return "", fmt.Errorf("relationship %q not found", relID)
}

// resolveXLSXTarget resolves an internal relationship target, a URI reference
// that is absolute from the package root ("/xl/worksheets/sheet1.xml") or
// relative to the folder of the part that owns it. One that leaves the package
// is refused.
func resolveXLSXTarget(owner, target string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(target))
	if err != nil || u.Scheme != "" || u.Host != "" || u.Path == "" {
		return "", fmt.Errorf("relationship target %q is not a part of the workbook", target)
	}
	rel, absolute := strings.CutPrefix(u.Path, "/")
	if !absolute {
		rel = path.Dir(owner) + "/" + rel
	}
	part := path.Clean(rel)
	if part == "." || part == ".." || strings.HasPrefix(part, "../") || strings.HasPrefix(part, "/") {
		return "", fmt.Errorf("relationship target %q points outside the workbook", target)
	}
	return part, nil
}
