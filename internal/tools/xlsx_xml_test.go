package tools

import (
	"encoding/xml"
	"strings"
	"testing"
)

const (
	xlsxTestWorkbook = `<?xml version="1.0" encoding="UTF-8"?>
<workbook xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><sheets><sheet name="Data" sheetId="1" r:id="rId1"/><sheet r:id="rId2" sheetId="2" name="P&amp;L"/></sheets><definedNames><definedName name="Data">Data!$A$1,MyData!$B$1,'Data'!$C$1</definedName></definedNames></workbook>`
	xlsxTestSheetOpen  = `<?xml version="1.0"?><worksheet xmlns="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><cols><col min="1" max="1"/></cols><sheetData>`
	xlsxTestSheetClose = `</sheetData><!-- kept --><pageMargins left="0.7"/></worksheet>`
)

// xlsxTestPackage is a workbook whose "Data" sheet holds rows; rels is the
// body of xl/_rels/workbook.xml.rels ("" = one in the usual attribute order).
func xlsxTestPackage(rows, rels string) *xlsxPackage {
	if rels == "" {
		rels = `<Relationship Id="rId1" Type="t" Target="worksheets/sheet1.xml"/>`
	}
	return &xlsxPackage{files: map[string][]byte{
		"xl/workbook.xml":            []byte(xlsxTestWorkbook),
		"xl/_rels/workbook.xml.rels": []byte(`<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">` + rels + `</Relationships>`),
		"xl/worksheets/sheet1.xml":   []byte(xlsxTestSheetOpen + rows + xlsxTestSheetClose),
		"xl/styles.xml":              []byte(`<styleSheet/>`),
	}}
}

func TestXLSXRelationshipResolution(t *testing.T) {
	t.Parallel()
	const want = "xl/worksheets/sheet1.xml"
	for name, tc := range map[string]struct{ rels, err string }{
		"id first":           {rels: `<Relationship Id="rId1" Type="t" Target="worksheets/sheet1.xml"/>`},
		"target first":       {rels: `<Relationship Target="worksheets/sheet1.xml" Type="t" Id="rId1"/>`},
		"single quotes":      {rels: `<Relationship Target='worksheets/sheet1.xml' Id='rId1'></Relationship>`},
		"absolute":           {rels: `<Relationship Type="t" Target="/xl/worksheets/sheet1.xml" Id="rId1"/>`},
		"dot segments":       {rels: `<Relationship Id="rId1" Target="../xl/./worksheets/sheet1.xml"/>`},
		"percent-encoded":    {rels: `<Relationship Id="rId1" Target="worksheets/sheet%31.xml"/>`},
		"another id first":   {rels: `<Relationship Id="rId9" Target="styles.xml"/><Relationship Target="worksheets/sheet1.xml" Id="rId1"/>`},
		"escapes":            {rels: `<Relationship Id="rId1" Target="../../etc/passwd"/>`, err: "outside the workbook"},
		"escapes encoded":    {rels: `<Relationship Id="rId1" Target="%2e%2e/%2e%2e/etc/passwd"/>`, err: "outside the workbook"},
		"escapes from root":  {rels: `<Relationship Id="rId1" Target="/../xl/worksheets/sheet1.xml"/>`, err: "outside the workbook"},
		"external mode":      {rels: `<Relationship Id="rId1" Target="worksheets/sheet1.xml" TargetMode="External"/>`, err: "outside the workbook"},
		"a URL":              {rels: `<Relationship Id="rId1" Target="https://example.com/xl/worksheets/sheet1.xml"/>`, err: "not a part"},
		"a host":             {rels: `<Relationship Id="rId1" Target="//example.com/sheet1.xml"/>`, err: "not a part"},
		"no such part":       {rels: `<Relationship Id="rId1" Target="worksheets/sheet7.xml"/>`, err: "not found"},
		"no such id":         {rels: `<Relationship Id="rId5" Target="worksheets/sheet1.xml"/>`, err: `"rId1" not found`},
		"malformed rels XML": {rels: `<Relationship Id="rId1"`, err: "parse"},
	} {
		got, err := xlsxWorksheetPath(xlsxTestPackage("", tc.rels), "Data")
		if tc.err == "" && (err != nil || got != want) {
			t.Errorf("%s: %q, %v; want %q", name, got, err, want)
		}
		if tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
			t.Errorf("%s: %q, err %v; want an error with %q", name, got, err, tc.err)
		}
	}
}

// Each edit replaces or inserts one cell; every other byte of the sheet is
// checked by comparing the whole part.
func TestXLSXSetCell(t *testing.T) {
	t.Parallel()
	const formula = `<c r="B1" s="3"><f>SUM(A2:A9)</f><v>42</v></c>`
	text := func(ref, attrs, value string) string {
		return `<c r="` + ref + `"` + attrs + ` t="inlineStr"><is><t>` + value + `</t></is></c>`
	}
	for name, tc := range map[string]struct{ rows, cell, value, want string }{
		"self-closing cell before a formula": {
			`<row r="1"><c r="A1" s="7"/>` + formula + `</row>`, "A1", "x",
			`<row r="1">` + text("A1", ` s="7"`, "x") + formula + `</row>`},
		"formula cell after a self-closing one": {
			`<row r="1"><c r="A1" s="7"/><c r="B1"/><c r="C1"><v>5</v></c></row>`, "C1", "x",
			`<row r="1"><c r="A1" s="7"/><c r="B1"/>` + text("C1", "", "x") + `</row>`},
		"self-closing row before a populated one": {
			`<row r="1" ht="20"/><row r="2"><c r="A2"><v>1</v></c></row>`, "B1", "x",
			`<row r="1" ht="20">` + text("B1", "", "x") + `</row><row r="2"><c r="A2"><v>1</v></c></row>`},
		"currency": {`<row r="1"><c r="A1"><v>1</v></c>` + formula + `</row>`, "A1", "$1,234.56",
			`<row r="1">` + text("A1", "", "$1,234.56") + formula + `</row>`},
		"$0":           {`<row r="1"><c r="A1"><v>1</v></c></row>`, "A1", "$0", `<row r="1">` + text("A1", "", "$0") + `</row>`},
		"$1":           {`<row r="1"><c r="A1"><v>1</v></c></row>`, "A1", "$1", `<row r="1">` + text("A1", "", "$1") + `</row>`},
		"${1} new row": {``, "A1", "${1}", `<row r="1">` + text("A1", "", "${1}") + `</row>`},
		"cells stay in order": {`<row r="1"><c r="A1"/><c r="AA1"/></row>`, "Z1", "x",
			`<row r="1"><c r="A1"/>` + text("Z1", "", "x") + `<c r="AA1"/></row>`},
		"rows stay in order": {`<row r="1"/><row r="10"/>`, "A9", "x",
			`<row r="1"/><row r="9">` + text("A9", "", "x") + `</row><row r="10"/>`},
		"row 1 is not row 10": {`<row r="10"><c r="A10"/></row>`, "A1", "x",
			`<row r="1">` + text("A1", "", "x") + `</row><row r="10"><c r="A10"/></row>`},
		"implicit positions": {`<row><c/><c><v>2</v></c></row><row><c/></row>`, "B1", "x",
			`<row><c/>` + text("B1", "", "x") + `</row><row><c/></row>`},
		"markup and padding": {``, "A1", " a<b & \"c\" ",
			`<row r="1"><c r="A1" t="inlineStr"><is><t xml:space="preserve"> a&lt;b &amp; &#34;c&#34; </t></is></c></row>`},
		"lower-case coordinate": {``, " b2 ", "x", `<row r="2">` + text("B2", "", "x") + `</row>`},
	} {
		pkg := xlsxTestPackage(tc.rows, "")
		if err := setXLSXCell(pkg, "Data", tc.cell, tc.value); err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if got, want := string(pkg.files["xl/worksheets/sheet1.xml"]), xlsxTestSheetOpen+tc.want+xlsxTestSheetClose; got != want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, want)
		}
		if string(pkg.files["xl/workbook.xml"]) != xlsxTestWorkbook || string(pkg.files["xl/styles.xml"]) != "<styleSheet/>" {
			t.Errorf("%s: an untouched part changed", name)
		}
	}
}

func TestXLSXSetCell_PrefixedAndEmptySheetData(t *testing.T) {
	t.Parallel()
	pkg := xlsxTestPackage("", "")
	pkg.files["xl/worksheets/sheet1.xml"] = []byte(`<x:worksheet xmlns:x="http://schemas.openxmlformats.org/spreadsheetml/2006/main"><x:sheetData /></x:worksheet>`)
	if err := setXLSXCell(pkg, "Data", "A1", "v"); err != nil {
		t.Fatal(err)
	}
	got := string(pkg.files["xl/worksheets/sheet1.xml"])
	if !strings.Contains(got, `<x:row r="1"><x:c r="A1" t="inlineStr"><x:is><x:t>v</x:t></x:is></x:c></x:row></x:sheetData></x:worksheet>`) {
		t.Fatalf("got %s", got)
	}
	if err := walkXML([]byte(got), func(xml.Token, int, int) error { return nil }); err != nil {
		t.Fatalf("not well-formed: %v", err)
	}
}

func TestXLSXSetCell_Refusals(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ rows, sheet, cell, err string }{
		"shared formula anchor": {`<row r="1"><c r="A1"><f t="shared" ref="A1:A3" si="0">B1</f><v>1</v></c></row>`, "Data", "A1", "fills other cells"},
		"unknown sheet":         {``, "Nope", "A1", "not found"},
		"row zero":              {``, "Data", "A0", "invalid cell"},
		"past the last column":  {``, "Data", "XFE1", "invalid cell"},
		"past the last row":     {``, "Data", "A1048577", "invalid cell"},
		"malformed sheet":       {`<row r="1">`, "Data", "A1", "worksheet"},
	} {
		pkg := xlsxTestPackage(tc.rows, "")
		before := string(pkg.files["xl/worksheets/sheet1.xml"])
		err := setXLSXCell(pkg, tc.sheet, tc.cell, "x")
		if err == nil || !strings.Contains(err.Error(), tc.err) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.err)
		}
		if string(pkg.files["xl/worksheets/sheet1.xml"]) != before {
			t.Errorf("%s: a refused edit changed the sheet", name)
		}
	}
}

func TestXLSXRenameSheet(t *testing.T) {
	t.Parallel()
	pkg := xlsxTestPackage("", "")
	pkg.files["docProps/app.xml"] = []byte(`<P><lpstr>Data</lpstr><lpstr>P&amp;L</lpstr></P>`)
	if err := renameXLSXSheet(pkg, "Data", "Cost $1 & Q'1"); err != nil {
		t.Fatal(err)
	}
	got := string(pkg.files["xl/workbook.xml"])
	want := strings.Replace(xlsxTestWorkbook, `<sheet name="Data"`, `<sheet name="Cost $1 &amp; Q&#39;1"`, 1)
	// The defined name that is also called Data keeps its name; its
	// references follow the sheet, and MyData is another sheet.
	ref := `&#39;Cost $1 &amp; Q&#39;&#39;1&#39;!`
	want = strings.Replace(want, `>Data!$A$1,MyData!$B$1,'Data'!$C$1<`, `>`+ref+`$A$1,MyData!$B$1,`+ref+`$C$1<`, 1)
	if got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	if app := string(pkg.files["docProps/app.xml"]); !strings.Contains(app, `<lpstr>Cost $1 &amp; Q&#39;1</lpstr>`) {
		t.Fatalf("app.xml: %s", app)
	}
	sheets, err := xlsxSheets(pkg.files["xl/workbook.xml"])
	if err != nil || len(sheets) != 2 || sheets[0].Name != "Cost $1 & Q'1" || sheets[1] != (xlsxSheet{"P&L", "rId2"}) {
		t.Fatalf("sheets = %+v, %v", sheets, err)
	}
	// Attributes in another order, and a name written escaped.
	if err := renameXLSXSheet(pkg, "P&L", "PnL"); err != nil || !strings.Contains(string(pkg.files["xl/workbook.xml"]), `sheetId="2" name="PnL"/>`) {
		t.Fatalf("%v: %s", err, pkg.files["xl/workbook.xml"])
	}
	if err := renameXLSXSheet(pkg, "Nope", "x"); err == nil {
		t.Fatal("renamed a sheet that is not there")
	}
}

func TestXLSXInspectCountsFormulas(t *testing.T) {
	t.Parallel()
	pkg := xlsxTestPackage(`<row r="1"><c r="A1"/><c r="B1"><f>1</f><v>1</v></c><c r="C1"><f t="shared" si="0"/><v>1</v></c><c r="D1"><f>2</f></c><c r="E1"><v>9</v></c></row>`, "")
	out, err := inspectXLSX(pkg)
	if err != nil || !strings.Contains(out, `"formula_cells": 3`) || !strings.Contains(out, `"cached_formula_cells": 2`) ||
		!strings.Contains(out, `"P\u0026L"`) || strings.Contains(out, "invalid_worksheet_parts") {
		t.Fatalf("%v: %s", err, out)
	}
	pkg.files["xl/worksheets/sheet1.xml"] = []byte(`<worksheet><c>`)
	if out, _ = inspectXLSX(pkg); !strings.Contains(out, `"xl/worksheets/sheet1.xml"`) {
		t.Fatalf("a malformed sheet is not reported: %s", out)
	}
}

func TestRenameSheetRefs(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		`IF(A1="Data!",Data!$A$1,0)`:                       `IF(A1="Data!",'Report'!$A$1,0)`,
		`IF(A1="'Data'!",'Data'!$A$1,0)`:                   `IF(A1="'Data'!",'Report'!$A$1,0)`,
		`IF(A1="say ""Data!"" now",Data!A1,0)`:             `IF(A1="say ""Data!"" now",'Report'!A1,0)`,
		`IF(A1="""Data!",Data!A1,"Data!""")`:               `IF(A1="""Data!",'Report'!A1,"Data!""")`,
		`""&Data!A1&"it's"&Data!B1`:                        `""&'Report'!A1&"it's"&'Report'!B1`,
		`'My "x'!A1+Data!A1+'It''s Data'!A1`:               `'My "x'!A1+'Report'!A1+'It''s Data'!A1`,
		`SUM(Data!A1:Data!B2,MyData!A1,éData!A1)`:          `SUM('Report'!A1:'Report'!B2,MyData!A1,éData!A1)`,
		`[1]Data!A1+Data!A1`:                               `[1]Data!A1+'Report'!A1`,
		`Data!A1&"unclosed Data!`:                          `'Report'!A1&"unclosed Data!`,
		`SUM(Table1[[Data!Amount]])+Data!A1`:               `SUM(Table1[[Data!Amount]])+'Report'!A1`,
		`T[Data!x]+T[[#All],[a]:[Data!b]]+Data!A1`:         `T[Data!x]+T[[#All],[a]:[Data!b]]+'Report'!A1`,
		`T[[a'] Data!b]]+T['[Data!c]+Data!A1`:              `T[[a'] Data!b]]+T['[Data!c]+'Report'!A1`,
		`T[it''s "Data!]+Data!A1&"[Data!"&Data!B1`:         `T[it''s "Data!]+'Report'!A1&"[Data!"&'Report'!B1`,
		`[Data!.xlsx]Data!A1+'[Book.xlsx]Data'!A1+Data!A1`: `[Data!.xlsx]Data!A1+'[Book.xlsx]Data'!A1+'Report'!A1`,
		`Data!A1+T[[Data!`:                                 `'Report'!A1+T[[Data!`,
	} {
		if got := renameSheetRefs(in, "Data", "Report"); got != want {
			t.Errorf("%s:\n got %s\nwant %s", in, got, want)
		}
	}
	if got := renameSheetRefs(`'It''s "Q1"'!A1&"'It''s "`, `It's "Q1"`, `Bob's`); got != `'Bob''s'!A1&"'It''s "` {
		t.Errorf("quoted names: %s", got)
	}

	// Through the workbook, where the formula's quotes may be XML-escaped.
	pkg := xlsxTestPackage("", "")
	pkg.files["xl/workbook.xml"] = []byte(strings.Replace(xlsxTestWorkbook, `>Data!$A$1,`, `>IF(A1=&quot;Data!&quot;,Data!$A$1,0),`, 1))
	if err := renameXLSXSheet(pkg, "Data", "Report"); err != nil {
		t.Fatal(err)
	}
	if got := string(pkg.files["xl/workbook.xml"]); !strings.Contains(got, `>IF(A1=&#34;Data!&#34;,&#39;Report&#39;!$A$1,0),`) {
		t.Errorf("workbook: %s", got)
	}
}
