# HeLLM LLM API Gateway

Implementasi **LLM API Gateway** (Go) sesuai `PRD.md`: single entry point untuk
provider lokal (local-first) dan cloud, dengan billing token, MCP, RAG, agentic
runtime, streaming, dan isolasi workspace.

## Menjalankan

```bash
go build ./...
go test ./...

# Jalankan gateway (config default: configs/config.yaml)
go run ./cmd/gateway
```

Atau dengan Docker:

```bash
docker build -f build/Dockerfile -t hellm-gateway .
docker run --rm -p 8080:8080 hellm-gateway
```

Atau dengan Docker Compose (rekomendasi, audit log tersimpan di volume):

```bash
cp .env.example .env   # isi HELLM_ADMIN_KEY dan HELLM_JWT_SECRET
docker compose up -d --build
docker compose logs -f gateway
docker compose down
```

Container listening di port 8080. Audit log disimpan di volume `hellm-data`
(`/app/data/audit.jsonl`), sehingga tidak hilang saat container di-restart atau
dihapus. Untuk memakai konfigurasi sendiri, mount file ke
`/app/configs/config.yaml` dan set `HELLM_CONFIG=/app/configs/config.yaml`.

Keamanan: image default memuat `configs/config.yaml` (termasuk API key demo)
ke dalam image. Untuk production, jangan pakai kunci demo — buat config sendiri,
mount read-only ke `/app/configs/config.yaml`, dan sediakan
`HELLM_ADMIN_KEY`/`HELLM_JWT_SECRET` lewat secret/env aman.

Catatan: base URL provider lokal (`localhost:11434`, dll.) merujuk ke dalam
container. Jika Ollama/vLLM berjalan di host, ubah `base_url` di config menjadi
alamat host yang dapat diakses container, mis. `http://host.docker.internal:11434/v1`
(Linux: tambah `--add-host=host.docker.internal:host-gateway` pada `docker run`).

Health check dan metrik:

```bash
curl localhost:8080/health
curl localhost:8080/metrics
```

### Menggunakan 9Router sebagai upstream

[9Router](https://github.com/decolua/9router) adalah router LLM open-source
berbasis OpenAI-compatible yang menyatukan banyak provider dengan combo dan
fallback otomatis. Gateway memakainya lewat provider `nine_router`:

```bash
npm install -g 9router
9router    # dashboard http://localhost:20128, API http://localhost:20128/v1
```

Tambahkan provider + koneksi API key di dashboard, salin API key dari halaman
**Endpoint & Key**, lalu jalankan gateway:

```bash
export NINEROUTER_API_KEY=key-dari-dashboard
export NINEROUTER_BASE_URL=http://localhost:20128/v1   # opsional, ini default
go run ./cmd/gateway
```

Contoh model 9Router (bisa dipakai langsung atau lewat alias di
`configs/model_aliases.yaml`):

```bash
# Alias: nr-fast, nr-smart, nr-coder, nr-vision, nr-auto, coding
curl -s localhost:8080/v1/chat/completions \
  -H "Authorization: Bearer sk-demo-personal" \
  -H "Content-Type: application/json" \
  -d '{"model":"nr-smart","messages":[{"role":"user","content":"Halo"}]}'

# Model 9Router langsung (prefix cloud:)
curl -s localhost:8080/v1/chat/completions \
  -H "Authorization: Bearer sk-demo-personal" \
  -H "Content-Type: application/json" \
  -d '{"model":"cloud:nine_router/cc/claude-sonnet-4-20250514","messages":[{"role":"user","content":"Halo"}]}'
```

9Router di mesin/VPS lain cukup diarahkan lewat `NINEROUTER_BASE_URL`; API key
tetap hanya dipakai gateway di sisi server.

### Menjalankan di Google Colab / Kaggle (ngrok)

Notebook `notebooks/hellm_9router_colab_kaggle.ipynb` menyiapkan Go, 9Router,
gateway, dan tunnel ngrok dalam satu alur. Aktifkan Internet di notebook,
isi `NGROK_AUTHTOKEN` dan kredensial 9Router, lalu jalankan sel dari atas ke
bawah. Notebook mencetak URL publik gateway yang siap dipanggil dari mana saja.

### Kredensial demo

| Workspace | API key | Plan |
|-----------|---------|------|
| `ws_personal` | `sk-demo-personal` | Personal, 10 juta token/7 hari |
| `ws_org` | `sk-demo-org` | Organisasi, 10 juta × 3 member |
| `ws_enterprise` | `sk-demo-enterprise` | Enterprise, 50 juta (override) |

Ganti API key demo dan set `HELLM_ADMIN_KEY` sebelum deploy. Endpoint
`POST /local/models/{name}/load|unload` memerlukan header `X-Admin-Key`.

## Contoh

```bash
# Chat OpenAI-compatible
curl -s localhost:8080/v1/chat/completions \
  -H "Authorization: Bearer sk-demo-personal" \
  -H "Content-Type: application/json" \
  -d '{"model":"fast","messages":[{"role":"user","content":"Halo"}]}'

# Streaming SSE
curl -N localhost:8080/v1/chat/completions \
  -H "Authorization: Bearer sk-demo-personal" \
  -H "Content-Type: application/json" \
  -d '{"model":"fast","stream":true,"messages":[{"role":"user","content":"Halo"}]}'

# Cek quota
curl -s localhost:8080/workspace/quota \
  -H "Authorization: Bearer sk-demo-personal"

# Upload dokumen RAG
curl -s localhost:8080/rag/documents/upload \
  -H "Authorization: Bearer sk-demo-personal" \
  -F "file=@laporan.pdf" -F "title=Laporan Q4" -F "tags=finance,internal"

# Query RAG
curl -s localhost:8080/rag/query \
  -H "Authorization: Bearer sk-demo-personal" \
  -H "Content-Type: application/json" \
  -d '{"query":"isi laporan Q4","top_k":5}'

# MCP tool call
curl -s localhost:8080/mcp/tools/call \
  -H "Authorization: Bearer sk-demo-personal" \
  -H "Content-Type: application/json" \
  -d '{"tool":"hellm.billing.check_quota","params":{}}'

# Agentic task
curl -s localhost:8080/agent/run \
  -H "Authorization: Bearer sk-demo-personal" \
  -H "Content-Type: application/json" \
  -d '{"goal":"Rangkum dokumen terbaru","config":{"max_iterations":5}}'
```

## Fitur yang diimplementasikan

- **Routing local-first** (`internal/gateway/router.go`): alias model, prefix
  `local:`/`cloud:`, health check ber-TTL, fallback cloud, dan tiering otomatis
  berdasarkan EWMA latensi.
- **Provider** (`internal/provider`): OpenAI-compatible (Ollama, vLLM,
  llama.cpp server, LM Studio, TabbyAPI, OpenAI, Gemini OpenAI endpoint),
  Anthropic Messages, plus admin Ollama (load/unload/VRAM stats).
- **Billing & quota** (`internal/billing`): reservasi atomik pra-request,
  settlement token aktual, siklus 7 hari, pooled per member, usage per model,
  laporan `/workspace/quota` dan `/workspace/usage`. Opsional mirror ke MCP
  billing server dengan fallback lokal.
- **MCP** (`internal/mcp`): server built-in tools (`hellm.billing.*`,
  `hellm.rag.*`, `hellm.workspace.*`, `hellm.tools.list`, `web_search`), proxy
  ke MCP server eksternal (JSON-RPC), endpoint HTTP + WebSocket.
- **RAG** (`internal/rag`): Docling sidecar dengan fallback ekstraksi teks,
  chunking ber-overlap, embedder Ollama/OpenAI/hash offline, vector index
  per-workspace, sitasi pada response chat.
- **Agentic runtime** (`internal/agent`): ReAct loop async, cancellation,
  timeout, batas iterasi, SSE progress, settlement billing per task.
- **Tenant & auth** (`internal/auth`): API key hashing, JWT HS256 opsional,
  header `X-Workspace-ID`, isolasi workspace pada RAG/tool/quota/audit.
- **Observability**: structured JSON log (request_id, workspace, model,
  token), audit log append-only JSONL, metrik Prometheus-style di `/metrics`.

## Endpoint utama

| Method | Path | Keterangan |
|--------|------|------------|
| POST | `/v1/chat/completions` | Chat OpenAI-compatible (+SSE) |
| POST | `/v1/messages` | Chat Anthropic-compatible (+SSE) |
| POST | `/gateway/chat` | Format native HeLLM |
| GET | `/v1/models` | Daftar model & alias |
| GET | `/workspace/quota`, `/workspace/usage`, `/workspace/audit` | Billing & audit |
| POST/GET | `/rag/documents/upload`, `/rag/documents`, `/rag/query` | RAG |
| DELETE | `/rag/documents/{doc_id}` | Hapus dokumen |
| POST | `/mcp/tools/list`, `/mcp/tools/call`, `/mcp/prompts/get` | MCP |
| GET | `/mcp/resources`, `/mcp/stream` (WS) | MCP |
| POST | `/agent/run` | Submit task agentik |
| GET | `/agent/status/{id}`, `/agent/result/{id}`, `/agent/stream/{id}` | Agent |
| DELETE | `/agent/cancel/{id}` | Cancel task |
| GET | `/local/models`, `/local/models/{name}/health`, `/local/gpu/stats` | Model lokal |
| POST | `/local/models/{name}/load|unload` | Admin Ollama |
| GET | `/health`, `/metrics` | Ops |

## Konfigurasi

- File: `configs/config.yaml` (bisa dioverride dengan `HELLM_CONFIG`).
- Alias model: `configs/model_aliases.yaml`.
- Environment override: `HELLM_SERVER_ADDR`, `HELLM_LOG_LEVEL`,
  `HELLM_AUTH_JWT_SECRET`, `HELLM_AUTH_ADMIN_KEY`, `HELLM_DATABASE_AUDIT_PATH`,
  `HELLM_BILLING_REMOTE_URL`, `HELLM_BILLING_REMOTE_KEY`, `HELLM_RAG_DOCLING_URL`,
  `HELLM_MCP_SEARCH_URL`, `HELLM_MCP_SEARCH_KEY`, `HELLM_EMBEDDER_TYPE`,
  `NINEROUTER_BASE_URL`, `NINEROUTER_API_KEY`.
- `${VAR}` di YAML diekspansi saat load, mis. `${OPENAI_API_KEY}`.
- Embedder `hash` dipakai bila `type` kosong agar RAG tetap jalan tanpa layanan
  eksternal; set `ollama` + `nomic-embed-text` untuk produksi.

## Batasan saat ini

- Store quota, RAG index, dan state agent masih in-memory (interface `Store`
  disiapkan untuk Redis/DB). Jalankan satu instance atau tambahkan backend
  bersama sebelum horizontal scale.
- Penghitung token bersifat estimasi konservatif; angka `usage` provider dipakai
  untuk billing akhir bila tersedia.
- OpenTelemetry tracing, NATS/RabbitMQ, dan PII detection belum diaktifkan.
- Docling, Ollama, dan cloud API key harus disediakan sendiri; tanpa itu
  gateway tetap boot dan mengembalikan error provider yang sesuai.
