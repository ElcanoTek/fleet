package tools

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"charm.land/fantasy"

	"github.com/ElcanoTek/fleet/internal/sandbox"
)

//go:embed python_bridge.py
var pythonBridgeScript []byte

// PythonBridgeScript returns the embedded bridge.py contents. Wired
// through to sandbox construction so the bridge ships as part of the
// Go binary (no separate distribution artifact).
func PythonBridgeScript() []byte { return pythonBridgeScript }

// RunPythonParams are the typed parameters for the run_python tool.
type RunPythonParams struct {
	Code           string   `json:"code" description:"The Python code to execute."`
	ReturnVars     []string `json:"return_vars,omitempty" description:"List of variable names to extract from the kernel after execution."`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty" description:"Maximum time in seconds to wait for Python execution. Defaults to 900 (a stricter host ceiling may apply)."`
	ResetKernel    bool     `json:"reset_kernel,omitempty" description:"Set true to wipe the kernel (discard all variables/imports) and start fresh before running this code. Only meaningful in persistent REPL mode; in per-turn mode the kernel is fresh each turn anyway."`
}

const runPythonDescription = "Runs Python in an IPython kernel inside the sandbox: data work, charts, Excel and PDF files, images, parsing, ML.\n\n" +
	"PRE-INSTALLED (do not pip-install): " +
	"data/SQL: pandas, numpy, scipy, statsmodels, sympy, networkx, duckdb, pyarrow, scikit-learn, rapidfuzz; " +
	"charts: matplotlib, seaborn, plotly; " +
	"spreadsheets: openpyxl, xlsxwriter, xlrd, python-calamine (fast .xlsx/.xls/.xlsb/.ods via pandas engine='calamine'); " +
	"PDF/office/images: pypdf, pdfplumber (tables/text), pypdfium2 (render), reportlab, weasyprint (HTML->PDF), python-pptx, python-docx, pillow; " +
	"web/templating/validation: beautifulsoup4, lxml, jinja2, markdown, jsonschema, pydantic, pyyaml, pytz, brotli, requests, httpx, tabulate, tqdm. " +
	"Fleet's other tools are not Python modules; call them directly. Workspace and network are the same as bash's.\n\n" +
	"KERNEL: calls within one turn share it. By default ('per-turn' mode, and always in Lockdown chats) it is destroyed when the turn ends, so write to a workspace file whatever a later turn needs; if the server runs FLEET_PYTHON_REPL_MODE='persistent', variables also survive across turns. A cancelled or timed-out cell kills the whole sandbox: variables are lost and further sandbox calls this turn are refused, but files survive.\n\n" +
	"OUTPUT: end every call with something you can check (print a row count or key value, or the path of the file written). Re-running identical code is blocked.\n\n" +
	"IMAGES: figures shown with `plt.show()` or `display(fig)` appear inline in the chat by themselves, and their paths come back in image_files. For a named file use `plt.savefig('chart.png')` and `![caption](chart.png)`. Never base64-encode an image into HTML.\n\n" +
	"DOWNLOAD LINKS: to give the user a workspace file, link its bare relative path as it is on disk: `[Report.xlsx](Report.xlsx)`, `[Data](out/data.csv)`. No `sandbox:`, `file://` or absolute path, and no percent-encoding. This is the only way to offer a download in chat.\n\n" +
	"PASSING DATA ON: there is NO `${tool:...}` or other placeholder substitution; the next tool gets that text literally. Return small values with return_vars and copy them into the next call. For more than about 10 KB, write a workspace file and pass its path; oversized results are cut to a bounded summary."

const defaultPythonTimeoutSeconds = 900

// NewRunPythonTool returns a run_python tool bound to the given
// per-turn sandbox. The caller MUST pass a non-nil sandbox from the
// pool; the lifetime of the python kernel is the lifetime of that
// sandbox, which is the lifetime of the turn. A nil sandbox surfaces
// as a tool-call failure at runtime — there is no host-mode fallback.
func NewRunPythonTool(sb *sandbox.Sandbox) fantasy.AgentTool {
	return fantasy.NewAgentTool("run_python", runPythonDescription,
		func(ctx context.Context, params RunPythonParams, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
			result, err := runPythonWithSandbox(ctx, sb, params)
			if err != nil {
				return fantasy.NewTextErrorResponse(err.Error()), nil
			}
			return fantasy.NewTextResponse(result), nil
		})
}

// pythonResponse is the wire shape the run_python tool returns to the
// LLM (matches the shape the legacy in-process implementation produced
// so cached tool-result fingerprints don't change).
type pythonResponse struct {
	Status           string                       `json:"status"`
	Output           string                       `json:"output,omitempty"`
	Stdout           string                       `json:"stdout"`
	Stderr           string                       `json:"stderr"`
	Vars             map[string]any               `json:"vars"`
	Error            string                       `json:"error"`
	Hint             string                       `json:"hint,omitempty"`
	BridgeTruncation map[string]bridgeCaptureInfo `json:"bridge_truncation,omitempty"`
	ExecutionTimeMs  int64                        `json:"execution_time_ms,omitempty"`
	// ImageFiles are workspace-relative paths to figures the kernel produced
	// (matplotlib etc.), saved by the bridge so the chat UI renders them inline
	// (#213). Small path strings only — never base64 — so the model can
	// reference one later without paying the image's token cost.
	ImageFiles []string `json:"image_files,omitempty"`
}

// emptyOutputHint is appended to a successful run_python result that produced
// no output at all. An all-empty success response is information-free: it
// gives the model nothing to verify and nothing to anchor its next step, and
// at low temperature an unchanged context makes the model resample the exact
// same call — OMC conv 95697a52 replayed one such call 34 times. The hint both
// injects novel tokens (breaking the deterministic fixed point) and steers the
// model toward leaving a verifiable trace next time.
const emptyOutputHint = "Code ran successfully but produced NO output — no stdout, no stderr, no vars. " +
	"Do not re-run the same code; an identical call will return this same empty result. " +
	"End every run_python call with a verifiable trace: print() a checkpoint (row counts, key values, len(html)), " +
	"or write your artifact to a workspace file and print its path and size."

// maybeAddEmptyOutputHint sets resp.Hint when a successful execution produced
// nothing the model can act on.
func maybeAddEmptyOutputHint(resp *pythonResponse) {
	if resp.Error != "" || strings.TrimSpace(resp.Stderr) != "" {
		return // failures carry their own signal
	}
	if strings.TrimSpace(resp.Output) != "" || strings.TrimSpace(resp.Stdout) != "" || len(resp.Vars) > 0 {
		return
	}
	if len(resp.ImageFiles) > 0 {
		return // a rendered figure is a verifiable trace on its own
	}
	resp.Hint = emptyOutputHint
}

type bridgeCaptureInfo struct {
	Truncated     bool `json:"truncated"`
	CapturedBytes int  `json:"captured_bytes"`
	TotalBytes    int  `json:"total_bytes"`
}

func runPythonWithSandbox(ctx context.Context, sb *sandbox.Sandbox, params RunPythonParams) (string, error) {
	if sb == nil {
		return "", fmt.Errorf("run_python requires a sandbox; pool.Take returned nil or was bypassed")
	}
	if params.Code == "" {
		return "", fmt.Errorf("code is required")
	}
	timeoutSeconds := params.TimeoutSeconds
	if timeoutSeconds <= 0 {
		timeoutSeconds = defaultPythonTimeoutSeconds
	}

	workspaceDir := ""
	if convID := ConversationIDFromContext(ctx); convID != "" {
		dir, err := EnsureWorkspaceDir(convID)
		if errors.Is(err, ErrWorkspaceDirLink) {
			// Same refusal as bash: a conversation directory that is a
			// symbolic link is never used, and the call does not quietly run
			// in the sandbox's default directory instead.
			return "", fmt.Errorf("conversation workspace unavailable: %w", err)
		}
		if err == nil {
			if abs, absErr := filepath.Abs(dir); absErr == nil {
				workspaceDir = abs
			} else {
				workspaceDir = dir
			}
		}
	}

	start := time.Now()
	out, runErr := sb.RunPython(ctx, sandbox.PythonRequest{
		Code:         params.Code,
		ReturnVars:   params.ReturnVars,
		Timeout:      time.Duration(timeoutSeconds) * time.Second,
		WorkspaceDir: workspaceDir,
		ResetKernel:  params.ResetKernel,
	})
	if runErr != nil {
		if errors.Is(runErr, sandbox.ErrPoisoned) {
			// The cell timed out or was cancelled and its sandbox is gone. Say
			// what that costs and what it does not, so the model saves its work
			// to files and carries on instead of ending the run.
			return "", fmt.Errorf("%w. A later call gets a fresh sandbox when one can be started: files in the workspace are kept, Python variables and imports are not. Do the work in smaller steps and save intermediate results to files", runErr)
		}
		return "", runErr
	}
	elapsed := time.Since(start)

	resp := pythonResponse{
		Status:          out.Status,
		Output:          out.Output,
		Stdout:          out.Stdout,
		Stderr:          out.Stderr,
		Vars:            out.Vars,
		Error:           out.Error,
		ExecutionTimeMs: elapsed.Milliseconds(),
		ImageFiles:      out.ImageFiles,
	}
	// Avoid sending stdout twice: python_bridge.py mirrors stdout into legacy
	// "output", doubling token usage and triggering output-ceiling truncation
	// at half the size. Keep "output" only when it carries content beyond
	// stdout (e.g. IPython expression results or errors without stdout).
	if resp.Stdout != "" && strings.TrimSpace(resp.Output) == strings.TrimSpace(resp.Stdout) {
		resp.Output = ""
	}
	if len(out.BridgeTruncation) > 0 {
		resp.BridgeTruncation = make(map[string]bridgeCaptureInfo, len(out.BridgeTruncation))
		for k, v := range out.BridgeTruncation {
			resp.BridgeTruncation[k] = bridgeCaptureInfo{
				Truncated:     v.Truncated,
				CapturedBytes: v.CapturedBytes,
				TotalBytes:    v.TotalBytes,
			}
		}
	}

	maybeAddEmptyOutputHint(&resp)

	jsonBytes, marshalErr := json.Marshal(resp)
	if marshalErr != nil {
		// JSON marshal failures shouldn't poison the turn — fall back to
		// the raw output. The marshal error is opaque to the model.
		return resp.Output, nil //nolint:nilerr // intentional: marshal failure falls back to raw output rather than erroring the turn; the marshal error is opaque to the model.
	}
	return string(jsonBytes), nil
}
