# Generic Sandbox Python Stack

## Background

Fleet's `run_python` tool executes model-written analysis, document, and reporting
code inside an ephemeral rootless Podman sandbox built from
[`config/default/sandbox/Containerfile`](../config/default/sandbox/Containerfile)
and [`config/default/sandbox/requirements.in`](../config/default/sandbox/requirements.in).
A production audit across all 14 live Fleet deployments surfaced recurring
`ModuleNotFoundError` and runtime `pip install` workarounds for common
validation, document, spreadsheet, and PDF libraries, alongside gaps relative to
the standard Python stacks that frontier models expect from Anthropic's Code
Execution container, ChatGPT Code Interpreter, and AWS Bedrock AgentCore.

## What shipped

### 19 pre-installed libraries added to the generic sandbox image

Every added library is actively maintained (2025–2026 releases), permissively
licensed (MIT, BSD, Apache-2.0, or MPL-2.0 — no GPL/AGPL), and verified for
Python 3.15 on both `linux/amd64` and `linux/arm64`.

- **Fedora 45 RPMs (14):**
  - Data, math, and graphs: `python3-statsmodels` (BSD-3-Clause), `python3-sympy`
    (BSD-3-Clause / MIT, pulling in `python3-mpmath`), `python3-networkx`
    (BSD-3-Clause), `python3-rapidfuzz` (MIT).
  - Spreadsheets and PDF/HTML reports: `python3-xlrd` (BSD), `python3-weasyprint`
    (BSD-3-Clause), `python3-jinja2` (BSD-3-Clause), `python3-markdown`
    (BSD-3-Clause).
  - Validation, encoding, HTTP, and utilities: `python3-jsonschema` (MIT),
    `python3-pydantic` (MIT), `python3-pytz` (MIT), `python3-brotli` (MIT),
    `python3-httpx` (BSD-3-Clause), `python3-tqdm` (MPL-2.0 / MIT).
- **Hash-locked PyPI wheels in `config/default/sandbox/requirements.in` /
  `requirements.txt` (5):**
  - `pdfplumber` (MIT) — structured PDF text and table extraction.
  - `pypdfium2` (Apache-2.0 / BSD-3-Clause) — Google PDFium bindings for fast
    PDF rendering to PIL images and text extraction.
  - `python-calamine` (MIT) — Rust-powered reader for `.xlsx`, `.xls`, `.xlsb`,
    and `.ods` workbooks (`pandas.read_excel(..., engine="calamine")`).
  - `plotly` (MIT) — interactive HTML charts and dashboards.
  - `duckdb` (MIT) — in-process SQL analytics over CSV, Parquet, JSON, and
    DataFrames.

All PyPI additions and their transitive dependencies are hash-locked in
`config/default/sandbox/requirements.txt` (`pip-compile --allow-unsafe
--generate-hashes --no-emit-index-url --strip-extras`), installed with
`--require-hashes --no-deps`, kept current by Dependabot, and verified by CI's
Grype container vulnerability scan and `scripts/check_pins_test.go`.

### Pillow is compiled, not installed from its wheel

A wheel can carry its own copies of C libraries, which `microdnf upgrade` cannot
update and Grype does not see. Pillow 13.0.0's wheel bundles Brotli 1.2.0, which
has the decoder overflow CVE-2026-111497. The Containerfile's `pillow-build`
stage therefore builds the hash-locked source release against Fedora's libraries
(Brotli 1.2.1), and the final stage copies only the result. The version still
comes from `requirements.txt`, so Dependabot moves it as before. The build fails
if a codec the wheel had is missing, or if any package brings its own
`libbrotli*.so`.

### Agent discoverability (single source of truth)

Rather than duplicating a 40-package manifest into the system prompt, the
pre-installed stack lives in the `run_python` tool description
([`internal/tools/python_repl.go`](../internal/tools/python_repl.go)), cached in
the static tool-schema prefix and guarded by
`TestContainerImageHasExpectedPackages` and `TestNativeToolDescriptions_StaySmall`.
The `PRE-INSTALLED` block is grouped by capability (`data/SQL`, `charts`,
`spreadsheets`, `PDF/office/images`, `web/templating/validation`) with explicit
`(do not pip-install)` guidance and quick library hints. Chart guidance in
[`internal/agent/prompt.go`](../internal/agent/prompt.go) and
[`internal/tools/generate_image.go`](../internal/tools/generate_image.go) was
updated to mention `matplotlib, seaborn or plotly`.

## Scope and client-owned sandbox images

These additions apply to the **generic default sandbox bundle**
(`config/default/sandbox/` → `ghcr.io/elcanotek/fleet-sandbox`). Deployments
running the generic bundle (which includes all 14 live production Fleets at the
time of shipping) pick them up automatically on `fleet update` per
[ADR-0100](adr/0100-signed-release-artifacts.md) and
[RELEASE-ARTIFACTS.md](RELEASE-ARTIFACTS.md).

Client config repositories that maintain their own custom
`sandbox/Containerfile` (for example, template or custom Kubernetes bundles) are
**not** automatically modified; those bundles either opt in explicitly or layer
on the release image via `ARG FLEET_SANDBOX_BASE`.

## Deviations and deliberate deferrals

- **Replaced `PyMuPDF` (`fitz`) with `pdfplumber` + `pypdfium2`:** `PyMuPDF` is
  dual-licensed under **AGPL-3.0** by Artifex, creating commercial SaaS license
  exposure. `pdfplumber` (MIT) and `pypdfium2` (Apache-2.0 / BSD-3-Clause)
  provide permissive table extraction, text extraction, and page rendering.
- **Replaced `odfpy` with `python-calamine`:** `odfpy` has had no release since
  January 2020. `python-calamine` (MIT, actively maintained) reads `.ods` along
  with `.xlsx`, `.xls`, and `.xlsb` via Pandas and was directly requested in
  production logs.
- **Excluded `esprima`:** Unmaintained since 2018, sdist-only, legacy `setup.py`.
- **Deferred `numbers-parser`:** Requires `protobuf>=7.36.0` (conflicting with
  Fedora 45's `python3-protobuf 6.33.5`) plus native `python-snappy` build
  dependencies.
- **Deferred `cairosvg`:** Pulls in 73 additional RPMs on `fedora-minimal:45`.
- **Excluded heavyweight ML/CV/browser/JVM/legacy packages:** `torch`,
  `onnxruntime`, `opencv-python`, `spacy`, `xgboost`, `playwright`, `tabula-py`
  (requires JVM), `pdfkit` (wraps unmaintained `wkhtmltopdf`), and `boto3`
  (host-only AWS SDK) are intentionally omitted to keep image size bounded and
  preserve sandbox boundaries.

## Verification

- Verified Python 3.15 `x86_64` and `aarch64` wheel hashes for every entry in
  `config/default/sandbox/requirements.txt`.
- Built `localhost/fleet-sandbox:latest` locally (1.96 GB) and ran an end-to-end
  functional smoke test across all 19 added libraries (`weasyprint` → `pdfplumber`
  + `pypdfium2`, `pandas.read_excel(..., engine="calamine")`, `duckdb`,
  `plotly`, `sympy`, `networkx`, `rapidfuzz`, `pydantic`, `jsonschema`,
  `jinja2`, `markdown`, `brotli`, `statsmodels`, `xlrd`, `pytz`, `httpx`,
  `tqdm`).
- Verified `TestNativeToolDescriptions_StaySmall`,
  `TestContainerImageHasExpectedPackages`, `go test ./internal/agent/...`,
  `go test ./scripts`, and CI's Grype container vulnerability scan (0 fixable
  CRITICAL/HIGH CVEs).
