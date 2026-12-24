package tools

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/sandbox"
)

// xlsxMaxBytes bounds the workbook the tool will load into memory for its
// pure-library zip/XML transform (download_url streams to disk and caps
// downloads separately).
const xlsxMaxBytes = 100 * 1024 * 1024

type XLSXParams struct {
	Action     string `json:"action" description:"Action to perform: inspect, rename_sheet, set_cell."`
	Path       string `json:"path" description:"Path to the .xlsx workbook."`
	OutputPath string `json:"output_path,omitempty" description:"Optional output path. If omitted, edits are made in place."`
	SheetName  string `json:"sheet_name,omitempty" description:"Worksheet name for set_cell, or current sheet name for rename_sheet."`
	NewName    string `json:"new_name,omitempty" description:"New worksheet name for rename_sheet."`
	Cell       string `json:"cell,omitempty" description:"Cell coordinate for set_cell, such as C1."`
	Value      string `json:"value,omitempty" description:"Plain text value for set_cell."`
}

// NewXLSXTool returns the xlsx_workbook tool, bound to the per-turn sandbox.
// The zip/XML transform is a pure in-memory library operation; the workbook
// bytes are read and written through the sandbox FileOp seam (#1083), so the
// tool performs no host file I/O. A nil sandbox fails closed.
func NewXLSXTool(sb *sandbox.Sandbox) fantasy.AgentTool {
	description := `Safely inspects and performs targeted edits on .xlsx workbooks without rebuilding them through pandas/openpyxl. Use this for formula-heavy Excel files before uploading to Fast.io. Actions: inspect validates package/workbook XML, lists sheets, and reports formula cache coverage; rename_sheet updates the workbook sheet name in-place; set_cell changes one cell's text value by editing only the target worksheet XML; the cell keeps its style. This preserves formulas, cached formula values, styles, images, and unrelated workbook parts.`
	return fantasy.NewAgentTool("xlsx_workbook", description,
		func(ctx context.Context, params XLSXParams, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
			out, err := runXLSXAction(ctx, sb, params)
			if err != nil {
				return fantasy.NewTextErrorResponse(err.Error()), nil
			}
			return fantasy.NewTextResponse(out), nil
		})
}

func runXLSXAction(ctx context.Context, sb *sandbox.Sandbox, params XLSXParams) (string, error) {
	if sb == nil {
		return "", fmt.Errorf("xlsx_workbook requires a sandbox; pool.Take returned nil or was bypassed")
	}
	resolved, err := resolveWorkspacePath(ctx, params.Path)
	if err != nil {
		return "", err
	}
	path, err := ValidatePathForRead(resolved)
	if err != nil {
		return "", err
	}
	raw, err := sandboxReadFile(ctx, sb, resolved, path, xlsxMaxBytes)
	if err != nil {
		return "", err
	}
	wb, err := parseXLSXPackage(raw)
	if err != nil {
		return "", err
	}
	switch params.Action {
	case "inspect":
		return inspectXLSX(wb)
	case "rename_sheet":
		if params.SheetName == "" || params.NewName == "" {
			return "", fmt.Errorf("rename_sheet requires sheet_name and new_name")
		}
		if err := renameXLSXSheet(wb, params.SheetName, params.NewName); err != nil {
			return "", err
		}
	case "set_cell":
		if params.SheetName == "" || params.Cell == "" {
			return "", fmt.Errorf("set_cell requires sheet_name and cell")
		}
		if err := setXLSXCell(wb, params.SheetName, params.Cell, params.Value); err != nil {
			return "", err
		}
	default:
		return "", fmt.Errorf("unsupported xlsx action %q", params.Action)
	}
	outPath, outResolved := path, resolved
	if params.OutputPath != "" {
		outResolved, err = resolveWorkspacePath(ctx, params.OutputPath)
		if err != nil {
			return "", err
		}
		outPath, err = ValidatePath(outResolved)
		if err != nil {
			return "", err
		}
	}
	packed, err := buildXLSXPackage(wb)
	if err != nil {
		return "", err
	}
	if err := sandboxWriteFile(ctx, sb, outResolved, outPath, packed); err != nil {
		return "", err
	}
	result := map[string]any{"status": "success", "path": outPath, "action": params.Action}
	b, _ := json.MarshalIndent(result, "", "  ")
	return string(b), nil
}

type xlsxPackage struct {
	order []string
	files map[string][]byte
}

// MaxXLSXDecompressedBytes is the total decompressed budget for one workbook's
// parts. Each part is held in memory while it is read, so this bound is also
// the peak-RSS bound for a hostile file. Real spreadsheets are megabytes
// decompressed; 512 MiB is far above any legitimate workbook while keeping a
// zip bomb to a survivable allocation. Shared with the upload sanitizer
// (internal/httpapi/xlsx_sanitize.go).
const MaxXLSXDecompressedBytes = 512 << 20

// MaxXLSXParts caps the number of zip entries parseXLSXPackage accepts. A
// real workbook has tens of parts (one per sheet, plus styles, themes and
// rels); the cap stops a package of millions of empty entries from costing
// per-entry bookkeeping the byte budget does not see.
const MaxXLSXParts = 10000

// zipCentralDirSig opens every zip central-directory file header ("PK\x01\x02").
var zipCentralDirSig = []byte{'P', 'K', 0x01, 0x02}

// ErrXLSXTooLarge reports a workbook whose parts decompress past the budget.
var ErrXLSXTooLarge = errors.New("workbook decompresses past the decompressed-size cap")

// ReadXLSXPart reads one zip entry, charging its decompressed size against
// *budget. It reads at most *budget+1 bytes, so a part that would exhaust the
// budget errors without the whole of it ever being decompressed into memory.
func ReadXLSXPart(f *zip.File, budget *int64) ([]byte, error) {
	rc, err := f.Open()
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", f.Name, err)
	}
	defer rc.Close()
	// +1 so exhausting the budget is distinguishable from landing exactly on it.
	data, err := io.ReadAll(io.LimitReader(rc, *budget+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", f.Name, err)
	}
	*budget -= int64(len(data))
	if *budget < 0 {
		return nil, fmt.Errorf("read %s: %w", f.Name, ErrXLSXTooLarge)
	}
	return data, nil
}

// parseXLSXPackage unpacks an in-memory .xlsx (zip) into its parts. The bytes
// arrive via the sandbox FileOp seam; nothing here touches the host filesystem.
func parseXLSXPackage(raw []byte) (*xlsxPackage, error) {
	return parseXLSXPackageWithin(raw, MaxXLSXDecompressedBytes)
}

// parseXLSXPackageWithin is parseXLSXPackage with an explicit decompressed
// budget, so tests can prove the bound without allocating 512 MiB.
func parseXLSXPackageWithin(raw []byte, limit int64) (*xlsxPackage, error) {
	// zip.NewReader allocates a *zip.File for every central-directory header
	// before returning, and it keeps reading headers until one fails to parse
	// (the end record's entry count is only checked modulo 65536), so neither
	// that count nor len(r.File) bounds the work. Every header it accepts starts
	// with the central-directory signature, so the number of signatures in the
	// raw bytes is an upper bound on the entries it would build: refuse past the
	// cap before parsing anything.
	if n := bytes.Count(raw, zipCentralDirSig); n > MaxXLSXParts {
		return nil, fmt.Errorf("workbook has %d or more parts, more than the %d-part cap", MaxXLSXParts+1, MaxXLSXParts)
	}
	r, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		return nil, err
	}
	if len(r.File) > MaxXLSXParts {
		return nil, fmt.Errorf("workbook has %d parts, more than the %d-part cap", len(r.File), MaxXLSXParts)
	}
	out := &xlsxPackage{files: map[string][]byte{}}
	// The raw bytes are model-controlled and bounded only COMPRESSED; deflate
	// expands up to ~1000x, so every part is charged against one
	// decompressed-bytes budget for the whole workbook.
	budget := limit
	for _, f := range r.File {
		data, err := ReadXLSXPart(f, &budget)
		if err != nil {
			return nil, err
		}
		name := filepath.ToSlash(f.Name)
		out.order = append(out.order, name)
		out.files[name] = data
	}
	return out, nil
}

// buildXLSXPackage re-zips the (possibly edited) parts in their original
// order. The result is handed to the sandbox FileOp seam, whose write is
// atomic — replacing the tmp-file + rename dance the host-side writer needed.
func buildXLSXPackage(pkg *xlsxPackage) ([]byte, error) {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	seen := map[string]bool{}
	for _, name := range pkg.order {
		data, ok := pkg.files[name]
		if !ok || seen[name] {
			continue
		}
		seen[name] = true
		fw, err := w.Create(name)
		if err != nil {
			_ = w.Close()
			return nil, err
		}
		if _, err := fw.Write(data); err != nil {
			_ = w.Close()
			return nil, err
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
