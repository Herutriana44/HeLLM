# PRD — AI/LLM API Gateway
**Platform:** HeLLM AI Platform  
**Komponen:** LLM API Gateway Service  
**Versi:** 1.0.1-draft  
**Status:** Draft  
**Tanggal:** 2026-12-03  
**Penulis:** Tim Produk

---

## 1. Overview

### 1.1 Latar Belakang

HeLLM AI Platform adalah platform AI generalis yang menyasar pengguna individu maupun organisasi untuk membangun, mengelola, dan menjalankan aplikasi berbasis LLM — mulai dari chatbot sederhana hingga pipeline agentic yang kompleks. Komponen inti yang menggerakkan seluruh kapabilitas AI platform ini adalah **LLM API Gateway**: sebuah lapisan layanan terpusat yang ditulis dalam **Go/Golang**, berfungsi sebagai single entry point untuk semua permintaan ke model LLM, mengelola routing, billing, rate limiting, tool calling, MCP protocol, dan RAG pipeline.

### 1.2 Problem Statement

| # | Masalah | Dampak |
|---|---------|--------|
| 1 | Pengguna generalis kesulitan mengakses berbagai provider LLM (OpenAI, Anthropic, Google, local) secara terpadu | Fragmentasi integrasi, biaya tinggi, learning curve besar |
| 2 | Tidak ada mekanisme terpusat untuk kontrol biaya token di level workspace/organisasi | Overspending, sulit audit penggunaan |
| 3 | Tool calling dan MCP protocol memerlukan orkestrasi kompleks | Developer harus handle sendiri, rawan bug dan inkonsistensi |
| 4 | RAG pipeline tersebar dan tidak terintegrasi dengan gateway | Latensi tinggi, duplikasi infrastruktur |
| 5 | Tidak ada model agentic yang bisa berjalan efisien di satu platform | Tiap agent butuh infrastruktur tersendiri |
| 6 | Ketergantungan penuh pada cloud LLM provider (OpenAI, Anthropic) menyebabkan biaya operasional tinggi dan data meninggalkan infrastruktur sendiri | Cost tidak terkontrol, risiko privasi data pengguna |

### 1.3 Solusi

LLM API Gateway yang dibangun dengan Go memberikan:
- **Unified endpoint** untuk semua LLM provider
- **Billing engine** terintegrasi berbasis token per siklus subscription
- **Native MCP support** untuk tool calling dan billing management (MCP milik HeLLM)
- **RAG middleware** dengan dukungan Docling dan pipeline dokumen
- **Agentic runtime** untuk orkestrasi multi-step AI task
- **Multi-tenant workspace** dengan isolasi per pengguna dan organisasi
- **Local-first LLM** — model lokal (Ollama, llama.cpp, vLLM) diprioritaskan sebagai backend utama untuk menekan biaya dan menjaga data di infrastruktur sendiri

---

## 2. Tujuan & Sasaran

### 2.1 Tujuan Produk

1. Menyediakan gateway LLM yang **cost-efficient**, andal, dan mudah dipakai oleh customer generalis.
2. Memungkinkan pengguna menjalankan **agentic AI workflow** tanpa harus membangun infrastruktur sendiri.
3. Mengelola **billing berbasis token** secara transparan dan akurat per workspace.
4. Mendukung **ekosistem MCP** milik HeLLM sebagai backbone tool management dan billing.
5. Memprioritaskan **model lokal self-hosted** sebagai provider utama demi cost-efficiency dan kedaulatan data, dengan cloud LLM sebagai fallback atau tier premium.

### 2.2 Metrik Keberhasilan (OKR)

| Metrik | Target 3 Bulan | Target 6 Bulan |
|--------|---------------|----------------|
| Latency P99 gateway routing | < 150ms | < 100ms |
| Token accounting accuracy | 99.9% | 99.99% |
| Uptime SLA | 99.5% | 99.9% |
| Jumlah pengguna aktif | 500 | 2.000 |
| Jumlah organisasi terdaftar | 50 | 200 |
| Throughput concurrent requests | 1.000 RPS | 5.000 RPS |

---

## 3. Scope

### 3.1 In Scope (Gateway Service)

- LLM request routing & provider abstraction
- Token counting, billing engine, quota enforcement
- MCP protocol handler (server & client side)
- Tool calling orchestration (function calling, parallel tool use)
- RAG pipeline middleware (Docling integration, chunking, vector store proxy)
- Agentic runtime (multi-step task, ReAct loop, tool chaining)
- Workspace & tenant isolation
- Subscription plan enforcement (Personal, Organisasi, Enterprise)
- Streaming response (SSE / WebSocket)
- Audit log & usage analytics per workspace

### 3.2 Out of Scope (PRD ini)

- Frontend chatbot UI
- Autentikasi & manajemen akun (ditangani Auth Service terpisah)
- Vector database management (hanya proxy dari gateway)
- Pembayaran & payment gateway (ditangani Billing Service terpisah)
- Model training / fine-tuning

---

## 4. Pengguna & Persona

### 4.1 Target Pengguna

**Customer Generalis** — pengguna yang tidak memiliki latar belakang teknis mendalam namun ingin memanfaatkan AI untuk produktivitas, otomasi, atau bisnis mereka.

### 4.2 Persona

**Persona A — Individual Profesional (Subscription Personal)**
- Nama: Reza, 28 tahun, content creator & freelancer
- Kebutuhan: Chatbot untuk riset, generate konten, ringkas dokumen
- Kepedulian: Hemat biaya, mudah dipakai, tidak perlu setup teknis
- Paket: Personal — 10 juta token/minggu

**Persona B — Tim Kecil / Startup (Subscription Organisasi)**
- Nama: Sari, CTO startup 15 orang
- Kebutuhan: Shared workspace, beberapa agent berjalan paralel, integrasi tool internal
- Kepedulian: Kontrol biaya per member, audit log, MCP untuk integrasi sistem internal
- Paket: Organisasi — pooled token quota, multi-workspace

**Persona C — Enterprise**
- Nama: Direktur IT perusahaan 500 karyawan
- Kebutuhan: SLA, dedicated capacity, custom model, compliance, SSO
- Kepedulian: Data residency, volume besar, support prioritas
- Paket: Enterprise — custom quota, dedicated instance

---

## 5. Arsitektur Sistem

### 5.1 High-Level Architecture

```
┌─────────────────────────────────────────────────────────────┐
│                      Client Layer                           │
│         (Chat UI / SDK / REST Client / MCP Client)         │
└───────────────────────┬─────────────────────────────────────┘
                        │ HTTPS / WebSocket / SSE
┌───────────────────────▼─────────────────────────────────────┐
│              LLM API Gateway (Go/Golang)                    │
│                                                             │
│  ┌─────────────┐  ┌──────────────┐  ┌──────────────────┐  │
│  │  Auth &     │  │  Rate Limit  │  │  Request Router  │  │
│  │  Tenant     │  │  & Quota     │  │  & Load Balance  │  │
│  │  Middleware │  │  Enforcement │  │                  │  │
│  └─────────────┘  └──────────────┘  └──────────────────┘  │
│                                                             │
│  ┌─────────────┐  ┌──────────────┐  ┌──────────────────┐  │
│  │  MCP        │  │  Tool Call   │  │  Agentic         │  │
│  │  Protocol   │  │  Orchestrator│  │  Runtime         │  │
│  │  Handler    │  │              │  │  (ReAct Loop)    │  │
│  └─────────────┘  └──────────────┘  └──────────────────┘  │
│                                                             │
│  ┌─────────────┐  ┌──────────────┐  ┌──────────────────┐  │
│  │  RAG        │  │  Token       │  │  Streaming       │  │
│  │  Middleware │  │  Counter &   │  │  Engine          │  │
│  │  (Docling)  │  │  Billing Eng │  │  (SSE/WS)        │  │
│  └─────────────┘  └──────────────┘  └──────────────────┘  │
│                                                             │
└──────┬───────────────────┬──────────────────┬──────────────┘
       │                   │                  │
┌──────▼──────┐  ┌──────▼──────┐  ┌─────────▼──────┐  ┌───────▼────────────┐
│  Local LLM  │  │  Cloud LLM  │  │  HeLLM MCP     │  │  RAG Backend       │
│  [PRIORITAS]│  │  [FALLBACK] │  │  Server        │  │  (Vector DB,       │
│  Ollama     │  │  OpenAI     │  │  (Billing Mgmt)│  │   Docling Parser)  │
│  vLLM       │  │  Anthropic  │  └────────────────┘  └────────────────────┘
│  llama.cpp  │  │  Google     │
│  TabbyAPI   │  └─────────────┘
└─────────────┘
```

### 5.2 Stack Teknologi

| Layer | Teknologi | Alasan |
|-------|-----------|--------|
| Gateway Core | **Go 1.22+** | Performa tinggi, low latency, goroutine-native untuk concurrent requests |
| HTTP Framework | **Fiber** atau **Chi** | Lightweight, production-ready |
| Streaming | **SSE + WebSocket** (gorilla/websocket) | Dukungan native streaming LLM response |
| Local Model Runtime | **Ollama** (primary) + **vLLM** (high-throughput) + **llama.cpp** (edge) | Tiga opsi runtime sesuai resource tersedia |
| Token Counting | Library tiktoken-go + custom counter (+ tokenizer lokal per model family) | Akurasi billing per provider, termasuk model lokal |
| MCP Protocol | Custom Go MCP implementation | Kompatibel dengan HeLLM MCP Server |
| RAG Middleware | Proxy ke Docling service (Python sidecar) | Parsing dokumen kompleks (PDF, DOCX, HTML) |
| Cache | **Redis** | Rate limit state, response cache, session context |
| Message Queue | **NATS** atau **RabbitMQ** | Async agentic task, audit log pipeline |
| Observability | **OpenTelemetry** + Prometheus + Grafana | Tracing, metrics, alerting |
| Auth | JWT validation middleware (delegasi ke Auth Service) | Stateless, cepat |
| Config | **Viper** + environment variables | 12-factor app compliant |

---

## 6. Fitur & Spesifikasi Fungsional

### 6.1 LLM Request Routing

**Deskripsi:** Gateway menerima request dalam format standar (OpenAI-compatible) dan meneruskannya ke provider yang sesuai berdasarkan model yang diminta, ketersediaan, dan prioritas biaya.

**Alur:**
```
Client Request (OpenAI-compatible format)
  → Auth middleware (validate JWT + workspace)
  → Quota check (token balance cukup?)
  → Model resolver (map model name → provider endpoint)
  → Provider proxy (stream/non-stream)
  → Token counter (hitung actual usage)
  → Billing deduction (kurangi quota workspace)
  → Response → Client
```

**Provider yang Didukung (v1) — Urutan Prioritas Routing:**

> ⚡ **Prinsip Local-First:** Gateway secara default mengarahkan request ke model lokal terlebih dahulu. Cloud provider hanya digunakan jika: (a) model lokal tidak tersedia/down, (b) user secara eksplisit memilih model cloud, atau (c) task membutuhkan kapabilitas yang hanya tersedia di cloud (vision kompleks, audio, dsb.).

**Tier 1 — Local/Self-Hosted (PRIORITAS UTAMA):**

| Backend | Model yang Didukung | Protokol | Use Case |
|---------|-------------------|----------|----------|
| **Ollama** | Qwen2.5 (0.5B–72B), Llama 3.1/3.3 (8B–70B), Mistral 7B/24B, Gemma 3 (1B–27B), Phi-4 (14B), DeepSeek-R1 (7B–32B), Qwen2.5-Coder (7B–32B) | OpenAI-compat REST | General chat, coding, RAG |
| **llama.cpp server** | Semua model GGUF (quantized Q4–Q8), termasuk Qwen2.5, Llama 3.x, Mistral | OpenAI-compat REST | Edge, low-resource deployment |
| **vLLM** | Qwen2.5 (72B+), Llama 3.3 (70B), DeepSeek-R1 (70B), Mistral Large | OpenAI-compat REST | High-throughput production, batch |
| **LM Studio Server** | Semua model GGUF | OpenAI-compat REST | Dev/staging environment |
| **TabbyAPI** | Exl2/GPTQ quantized models | OpenAI-compat REST | VRAM-efficient GPU inference |

**Model Lokal Rekomendasi per Use Case:**

| Use Case | Model Utama | Alternatif | VRAM Min |
|----------|-------------|-----------|----------|
| General chat (ringan) | `qwen2.5:7b` | `llama3.1:8b`, `gemma3:9b` | 6 GB |
| General chat (kualitas tinggi) | `qwen2.5:32b` | `mistral:24b`, `llama3.3:70b` | 24 GB |
| Coding & agentic | `qwen2.5-coder:32b` | `deepseek-r1:32b`, `codellama:34b` | 24 GB |
| Reasoning / math | `deepseek-r1:14b` | `qwen2.5:32b` (thinking mode) | 12 GB |
| Sangat ringan (edge) | `qwen2.5:1.5b` | `phi4-mini:3.8b`, `gemma3:1b` | 2 GB |
| Embedding / RAG | `nomic-embed-text` | `mxbai-embed-large`, `bge-m3` | 1 GB |
| Vision | `llava:13b` | `minicpm-v:8b`, `qwen2.5vl:7b` | 12 GB |

**Tier 2 — Cloud Provider (FALLBACK / PREMIUM):**

| Provider | Model | Kapan Digunakan |
|----------|-------|-----------------|
| OpenAI | GPT-4o, GPT-4o-mini, o3, o3-mini | Explicit request atau lokal unavailable |
| Anthropic | Claude Sonnet 4.5, Claude Haiku 3.5 | Explicit request atau task butuh long context > 128K |
| Google | Gemini 2.0 Flash, Gemini 2.5 Pro | Multimodal berat, long context > 200K |

**Model Routing Logic (di gateway):**
```
func resolveProvider(modelName string, workspace Workspace) Provider {
    // 1. Jika user request model dengan prefix "local:" → paksa lokal
    if strings.HasPrefix(modelName, "local:") {
        return LocalProvider
    }

    // 2. Jika user request model dengan prefix "cloud:" → paksa cloud
    if strings.HasPrefix(modelName, "cloud:") {
        return CloudProvider(modelName)
    }

    // 3. Default: coba lokal dulu (local-first policy)
    localModel := mapToLocalModel(modelName)  // e.g. "gpt-4o" → "qwen2.5:32b"
    if localProvider.IsHealthy(localModel) {
        return LocalProvider.WithModel(localModel)
    }

    // 4. Fallback ke cloud jika lokal tidak tersedia
    log.Warn("local model unavailable, falling back to cloud", "model", modelName)
    return CloudProvider(modelName)
}
```

**Model Name Aliasing (user-facing → internal):**
```yaml
# config/model_aliases.yaml
aliases:
  # Alias generik → local model default
  "fast"          : "local:qwen2.5:7b"
  "smart"         : "local:qwen2.5:32b"
  "coder"         : "local:qwen2.5-coder:32b"
  "thinker"       : "local:deepseek-r1:14b"
  "tiny"          : "local:qwen2.5:1.5b"

  # Alias cloud eksplisit
  "gpt-4o"        : "cloud:openai/gpt-4o"
  "claude-sonnet" : "cloud:anthropic/claude-sonnet-4-5"
  "gemini-flash"  : "cloud:google/gemini-2.0-flash"

  # Pass-through (auto-resolve via local-first)
  "qwen2.5:7b"       : "local:qwen2.5:7b"
  "llama3.1:8b"      : "local:llama3.1:8b"
  "deepseek-r1:14b"  : "local:deepseek-r1:14b"
```

**Local Model Health Check:**
```
GET /local/models                   # List model lokal yang ter-load
GET /local/models/:name/health      # Health + status model tertentu
POST /local/models/:name/load       # Trigger load model (admin only)
POST /local/models/:name/unload     # Unload model dari VRAM (admin only)
GET /local/gpu/stats                # VRAM usage, GPU utilization
```

**Endpoint:**
```
POST /v1/chat/completions       # OpenAI-compatible
POST /v1/messages               # Anthropic-compatible  
POST /gateway/chat              # Native HeLLM format
GET  /v1/models                 # List available models
```

**Request Format (HeLLM Native):**
```json
{
  "model": "gpt-4o-mini",
  "messages": [...],
  "stream": true,
  "workspace_id": "ws_xxx",
  "options": {
    "max_tokens": 2000,
    "temperature": 0.7,
    "enable_rag": false,
    "enable_tools": true
  }
}
```

---

### 6.2 Billing Engine & Token Management

**Deskripsi:** Sistem penghitungan dan pemotongan token real-time per workspace, dengan enforcement hard limit sebelum request diteruskan ke provider.

**Model Subscription:**

| Paket | Token/Minggu | Workspace | Harga | Notes |
|-------|-------------|-----------|-------|-------|
| Personal | 10 juta token | 1 (hanya milik sendiri) | [ditentukan Bisnis] | Shared pool |
| Organisasi | 10 juta token × member | Multi-workspace | [ditentukan Bisnis] | Pooled atau per-seat |
| Enterprise | Custom (unlimited pool) | Unlimited | Custom | Dedicated capacity, SLA |

**Siklus Billing:**
- Reset setiap 7 hari kalender dari tanggal mulai subscription
- Rollover: sisa token **tidak** diakumulasi (habis = habis)
- Overage: request ditolak (429) atau bisa diaktifkan top-up add-on

**Token Counting Rules:**
```
Total Token = prompt_tokens + completion_tokens
Prompt tokens  = semua pesan dalam konteks (system + history + user)
Completion     = token yang di-generate model
Overhead       = tool call schema + RAG context (dihitung sebagai prompt token)
```

**Data Model — Workspace Quota:**
```go
type WorkspaceQuota struct {
    WorkspaceID    string    `json:"workspace_id"`
    PlanType       string    `json:"plan_type"`       // personal, org, enterprise
    TokenLimit     int64     `json:"token_limit"`     // per siklus
    TokenUsed      int64     `json:"token_used"`      // atomic counter
    CycleStart     time.Time `json:"cycle_start"`
    CycleEnd       time.Time `json:"cycle_end"`
    LastUpdated    time.Time `json:"last_updated"`
}
```

**Enforcement Flow:**
```
Pre-request:  EstimatedToken ≤ (TokenLimit - TokenUsed) → ALLOW
              EstimatedToken >  (TokenLimit - TokenUsed) → REJECT 429
Post-request: Actual token dihitung → TokenUsed += actual
              Jika actual > estimated → reconcile (tidak retroactive reject)
```

**MCP Billing Tool (HeLLM MCP Server):**
Gateway memanggil HeLLM MCP Server untuk operasi billing berikut:

```json
// MCP Tool: check_quota
{
  "tool": "check_quota",
  "params": { "workspace_id": "ws_xxx" }
}

// MCP Tool: deduct_tokens
{
  "tool": "deduct_tokens",
  "params": {
    "workspace_id": "ws_xxx",
    "amount": 1500,
    "request_id": "req_yyy",
    "model": "gpt-4o-mini"
  }
}

// MCP Tool: get_usage_report
{
  "tool": "get_usage_report",
  "params": {
    "workspace_id": "ws_xxx",
    "period": "current_cycle"
  }
}
```

---

### 6.3 MCP Protocol Handler

**Deskripsi:** Gateway mengimplementasikan MCP (Model Context Protocol) sebagai server maupun client, memungkinkan chatbot dan agentic workflow memanggil tools secara terstandarisasi.

**Peran Gateway dalam MCP:**
1. **MCP Client** → memanggil HeLLM MCP Server (billing, tool management)
2. **MCP Server** → expose built-in tools ke LLM (web search, file ops, dsb.)
3. **MCP Proxy** → forward MCP calls dari LLM ke user-registered MCP servers

**Built-in MCP Tools yang Disediakan Gateway:**
```
zakir.billing.check_quota       → Cek sisa token workspace
zakir.billing.usage_summary     → Ringkasan pemakaian
zakir.rag.query                 → Query dokumen RAG workspace
zakir.workspace.get_context     → Ambil system context workspace
zakir.tools.list                → List tools yang tersedia
```

**MCP Endpoint:**
```
POST /mcp/tools/list            # List available tools
POST /mcp/tools/call            # Execute tool call
GET  /mcp/resources             # List MCP resources
POST /mcp/prompts/get           # Get prompt templates
WS   /mcp/stream                # Persistent MCP session via WebSocket
```

**Alur Tool Calling dalam Chat:**
```
LLM response mengandung tool_call
  → Gateway intercept tool_call
  → Resolve: built-in tool atau MCP proxy?
  → Execute tool
  → Inject tool_result ke conversation history
  → Re-invoke LLM dengan updated context
  → Loop hingga LLM menghasilkan final_text response
  → Return ke client (stream atau full)
```

---

### 6.4 Agentic Runtime

**Deskripsi:** Mesin eksekusi multi-step task yang memungkinkan LLM menjalankan serangkaian aksi secara otonom (ReAct pattern: Reason → Act → Observe → Repeat).

**Komponen:**
- **Task Planner:** menerima goal dari user, memecah jadi sub-task
- **Tool Executor:** menjalankan tools yang dibutuhkan setiap step
- **Context Manager:** menjaga conversation state antar step (dalam Redis)
- **Loop Controller:** mencegah infinite loop (max_iterations default: 10)
- **Result Aggregator:** menyusun hasil akhir dari semua step

**Endpoint:**
```
POST /agent/run                 # Submit agentic task (async)
GET  /agent/status/:task_id     # Cek status task
GET  /agent/result/:task_id     # Ambil hasil task
DELETE /agent/cancel/:task_id   # Cancel running task
SSE  /agent/stream/:task_id     # Stream progress real-time
```

**Agentic Task Request:**
```json
{
  "goal": "Riset topik AI terbaru 2026, rangkum jadi 5 poin, simpan ke workspace",
  "workspace_id": "ws_xxx",
  "tools": ["web_search", "zakir.rag.save", "zakir.workspace.note"],
  "config": {
    "max_iterations": 10,
    "max_tokens_per_step": 2000,
    "timeout_seconds": 300,
    "model": "gpt-4o-mini"
  }
}
```

**Task Response (SSE Stream):**
```json
// Event: step_start
{"step": 1, "action": "web_search", "query": "AI breakthroughs 2026"}

// Event: step_result  
{"step": 1, "result": "...", "tokens_used": 350}

// Event: step_start
{"step": 2, "action": "zakir.rag.save", "content": "..."}

// Event: task_complete
{"task_id": "task_zzz", "total_steps": 3, "total_tokens": 1200, "result": "..."}
```

---

### 6.5 RAG Middleware

**Deskripsi:** Pipeline Retrieval-Augmented Generation yang terintegrasi langsung di gateway, memungkinkan LLM menjawab berdasarkan dokumen yang diunggah ke workspace.

**Arsitektur RAG:**
```
Document Upload
  → Docling Parser (PDF, DOCX, HTML, TXT, Markdown, Spreadsheet)
  → Chunking Engine (semantic chunking, 512 token default)
  → Embedding Service (OpenAI text-embedding-3-small atau local)
  → Vector Store (Qdrant / Weaviate / pgvector)
  → Index per Workspace

Query Flow:
  User Query
  → Embedding query string
  → Vector similarity search (top-K chunks, default K=5)
  → Context injection ke prompt ("Berdasarkan dokumen berikut: {chunks}")
  → LLM completion dengan konteks RAG
  → Response + source citations
```

**Docling Integration:**
- Gateway memanggil Docling service sebagai Python sidecar via REST
- Docling menangani ekstraksi konten dari format dokumen kompleks:
  - PDF (termasuk tabel dan gambar)
  - DOCX / PPTX / XLSX
  - HTML & Markdown
  - Gambar (OCR via Docling)

**RAG Endpoint:**
```
POST /rag/documents/upload          # Upload dokumen ke workspace
GET  /rag/documents                 # List dokumen workspace
DELETE /rag/documents/:doc_id       # Hapus dokumen
POST /rag/query                     # Query RAG tanpa chat
POST /v1/chat/completions           # (rag_enabled: true) → auto RAG inject
```

**Upload Request:**
```json
{
  "workspace_id": "ws_xxx",
  "file": "<multipart>",
  "metadata": {
    "title": "Laporan Q4 2026",
    "tags": ["finance", "internal"],
    "chunking_strategy": "semantic",
    "chunk_size": 512
  }
}
```

**Chat dengan RAG (flag di request):**
```json
{
  "model": "gpt-4o-mini",
  "messages": [{"role": "user", "content": "Apa isi laporan Q4?"}],
  "options": {
    "enable_rag": true,
    "rag_top_k": 5,
    "rag_score_threshold": 0.75
  }
}
```

---

### 6.6 Workspace & Multi-Tenancy

**Deskripsi:** Isolasi data dan quota per workspace. Setiap pengguna personal punya 1 workspace; organisasi punya N workspace yang dikelola bersama.

**Workspace Model:**
```go
type Workspace struct {
    ID          string    `json:"id"`            // ws_xxx
    OwnerID     string    `json:"owner_id"`       // user atau org
    Type        string    `json:"type"`           // personal | org | enterprise
    Name        string    `json:"name"`
    Members     []Member  `json:"members"`        // untuk org/enterprise
    QuotaConfig Quota     `json:"quota_config"`
    MCPConfig   MCPConfig `json:"mcp_config"`     // registered MCP servers
    RAGConfig   RAGConfig `json:"rag_config"`     // vector store config
    CreatedAt   time.Time `json:"created_at"`
}
```

**Isolasi yang Dijamin:**
- Token quota: per workspace, tidak bocor antar workspace
- RAG index: dokumen hanya bisa diakses workspace yang sama
- Conversation history: tersimpan per workspace
- MCP tools: registrasi tool per workspace
- Audit log: per workspace, tidak cross-visible

---

### 6.7 Streaming Engine

**Deskripsi:** Semua response LLM dan agentic task dapat di-stream secara real-time ke client menggunakan Server-Sent Events (SSE) atau WebSocket.

**SSE Format:**
```
data: {"type":"content_delta","delta":"Halo","index":0}

data: {"type":"content_delta","delta":" dunia","index":1}

data: {"type":"usage","prompt_tokens":50,"completion_tokens":10}

data: {"type":"message_stop","stop_reason":"end_turn"}

data: [DONE]
```

**WebSocket (untuk agentic session panjang):**
- Persistent connection per session
- Mendukung cancellation (client kirim `{"type":"cancel"}`)
- Heartbeat setiap 30 detik

---

## 7. Spesifikasi Non-Fungsional

### 7.1 Performa

| Parameter | Target |
|-----------|--------|
| Latency tambahan gateway (non-LLM) | < 50ms P95 |
| Time-to-first-token (TTFT) | ≤ provider baseline + 50ms |
| Throughput | 1.000+ concurrent requests (fase 1) |
| Token accounting throughput | 10.000 deductions/detik |

### 7.2 Ketersediaan & Reliabilitas

| Parameter | Target |
|-----------|--------|
| Uptime SLA | 99.9% (Enterprise: 99.99%) |
| Recovery Time Objective (RTO) | < 5 menit |
| Recovery Point Objective (RPO) | < 1 menit (audit log) |
| Provider fallback | Otomatis ke provider backup dalam < 2 detik |

### 7.3 Keamanan

- Semua komunikasi via **TLS 1.3**
- API key per workspace, di-hash di database
- **Request signing** untuk MCP calls ke HeLLM MCP Server
- **Input sanitization** untuk mencegah prompt injection di level gateway
- **PII detection** (opsional, enterprise): scan dan mask PII sebelum dikirim ke provider
- Rate limiting berlapis: per IP, per API key, per workspace
- Audit log **immutable** (append-only, tidak bisa diedit/dihapus)

### 7.4 Observabilitas

```
Metrics (Prometheus):
  - gateway_request_total{model, provider, status, workspace}
  - gateway_latency_seconds{model, provider, type}
  - gateway_tokens_total{type, model, workspace}
  - gateway_quota_remaining{workspace}
  - mcp_tool_calls_total{tool, status}
  - rag_query_latency_seconds{workspace}
  - agent_task_duration_seconds{status}

Tracing (OpenTelemetry):
  - Trace setiap request dari masuk → provider → response
  - Span per middleware (auth, quota, routing, tool call, billing)

Logging (structured JSON):
  - Level: INFO, WARN, ERROR
  - Mandatory fields: request_id, workspace_id, model, latency, tokens
```

---

## 8. API Reference Summary

### 8.1 Base URL

```
Production:  https://api.zakir.ai/v1
Staging:     https://staging-api.zakir.ai/v1
```

### 8.2 Autentikasi

```
Authorization: Bearer <workspace_api_key>
X-Workspace-ID: ws_xxx
```

### 8.3 Endpoint Utama

| Method | Path | Deskripsi |
|--------|------|-----------|
| POST | `/v1/chat/completions` | LLM chat (OpenAI-compatible) |
| POST | `/v1/messages` | LLM chat (Anthropic-compatible) |
| GET | `/v1/models` | List model tersedia |
| POST | `/mcp/tools/call` | Eksekusi MCP tool |
| POST | `/rag/documents/upload` | Upload dokumen RAG |
| POST | `/rag/query` | Query RAG langsung |
| POST | `/agent/run` | Submit agentic task |
| GET | `/agent/stream/:task_id` | Stream progress agent |
| GET | `/workspace/quota` | Cek sisa quota token |
| GET | `/workspace/usage` | Laporan pemakaian |
| GET | `/health` | Health check |

### 8.4 Error Codes

| HTTP Code | Error Code | Deskripsi |
|-----------|------------|-----------|
| 400 | `invalid_request` | Request malformed |
| 401 | `unauthorized` | API key invalid |
| 403 | `forbidden` | Tidak punya akses resource |
| 429 | `quota_exceeded` | Token quota habis |
| 429 | `rate_limited` | Rate limit per-IP/key |
| 503 | `provider_unavailable` | Semua provider down |
| 504 | `provider_timeout` | Provider tidak respond |

---

## 9. Rencana Deployment

### 9.1 Infrastruktur

```
Production Stack:
├── Load Balancer (nginx / Traefik)
├── Gateway Instances (Go binary, horizontal scale)
│   ├── Instance 1 (Primary)
│   ├── Instance 2 (Primary)  
│   └── Instance N (auto-scale berdasarkan RPS)
├── Redis Cluster (quota state, rate limit, session)
├── NATS Cluster (async task queue, audit log stream)
├── Docling Sidecar (Python service, 1 per region)
└── Monitoring Stack (Prometheus + Grafana + Loki)
```

### 9.2 Deployment Strategy

- **Containerized** via Docker, orkestrasi dengan Kubernetes
- **Rolling update** — zero downtime deployment
- **Config via environment variable** (12-factor)
- **Health check** endpoint untuk readiness/liveness probe
- **Graceful shutdown** — drain in-flight requests sebelum terminasi

### 9.3 Fase Rilis

| Fase | Timeline | Deliverable |
|------|----------|-------------|
| **Alpha** | Minggu 1–4 | Core routing, billing engine dasar, **Ollama + llama.cpp integration (local-first)**, OpenAI-compat endpoint, model aliasing, health check lokal |
| **Beta** | Minggu 5–8 | MCP handler, tool calling, HeLLM MCP billing integration, **vLLM integration**, model tiering otomatis, local GPU stats endpoint |
| **RC** | Minggu 9–12 | RAG middleware (Docling + local embedding), agentic runtime, streaming, **cloud fallback circuit breaker** |
| **GA v1.0** | Minggu 13–16 | Full feature, load testing (prioritas local path), security audit, go-live |

---

## 10. Dependensi & Risiko

### 10.1 Dependensi Eksternal

| Dependensi | Jenis | Mitigasi Risiko |
|------------|-------|-----------------|
| HeLLM MCP Server | Internal | Sediakan mock server untuk dev/test |
| Ollama / vLLM / llama.cpp | Internal self-hosted | Jalankan minimal 2 runtime berbeda; health check tiap 15 detik |
| OpenAI / Anthropic / Google API | Eksternal (fallback) | Hanya dipakai jika lokal unavailable; bukan primary path |
| Docling (Python) | Internal sidecar | Fallback ke plain text extraction |
| Redis | Infrastruktur | Redis Sentinel / Cluster untuk HA |
| Vector Database | Infrastruktur | Abstraksi interface, mudah ganti provider |

### 10.2 Risiko & Mitigasi

| Risiko | Probabilitas | Dampak | Mitigasi |
|--------|-------------|--------|----------|
| Provider LLM down | Tinggi | Tinggi | Multi-provider fallback, circuit breaker |
| Token counting inaccurate | Sedang | Tinggi | Double-count audit, reconciliation job harian |
| HeLLM MCP Server downtime | Sedang | Tinggi | Cache quota lokal di Redis (TTL 60 detik) |
| Quota bypass via race condition | Rendah | Tinggi | Atomic Redis ops + pre-auth estimate |
| Latency spike saat RAG | Sedang | Sedang | Async RAG (pre-fetch), caching embedding |
| Local model lambat (VRAM kurang) | Sedang | Sedang | Model tiering otomatis — downgrade ke model lebih kecil jika latensi > threshold |
| Local model OOM / crash | Rendah | Tinggi | Watchdog process, auto-restart Ollama, fallback ke cloud sementara |
| Tokenizer lokal tidak akurat (billing) | Rendah | Sedang | Gunakan tokenizer resmi per model family (Qwen tiktoken, Llama sentencepiece) + reconciliation |

---

## 11. Open Questions

| # | Pertanyaan | Owner | Deadline |
|---|-----------|-------|----------|
| 1 | Vector database mana yang digunakan? (Qdrant vs pgvector vs Weaviate) | Tim Infra | Fase Alpha |
| 2 | Apakah rollover token diizinkan untuk paket Enterprise? | Product / Bisnis | Sebelum GA |
| 3 | ~~Model lokal apa yang akan disupport di v1?~~ **RESOLVED** — Lihat Section 6.1 Tier 1 (Qwen2.5, Llama 3.x, Mistral, DeepSeek-R1, Gemma 3, Phi-4) | Tim AI | ✅ Selesai |
| 3a | Berapa minimum GPU spec untuk deployment production lokal? (VRAM, jumlah GPU) | Tim Infra | Fase Alpha |
| 3b | Apakah vLLM dan Ollama dijalankan di node yang sama atau terpisah? | Tim Infra | Fase Alpha |
| 3c | Model lokal mana yang di-load secara default saat cold start? | Tim AI | Fase Beta |
| 4 | Apakah ada SLA tertulis untuk integrasi HeLLM MCP Server? | Tim MCP | Fase Alpha |
| 5 | Harga final per paket subscription (token-to-price mapping)? | Bisnis | Fase RC |
| 6 | PII detection wajib atau opsional di Enterprise? | Legal / Product | Fase RC |

---

## 12. Glossary

| Istilah | Definisi |
|---------|----------|
| **Gateway** | LLM API Gateway — komponen Go yang jadi entry point semua request AI |
| **Workspace** | Unit isolasi tenant (per user atau per organisasi) |
| **MCP** | Model Context Protocol — standar komunikasi tools ke LLM |
| **RAG** | Retrieval-Augmented Generation — LLM dijawab berdasarkan dokumen |
| **Docling** | Library Python untuk parsing dokumen kompleks (PDF, DOCX, dsb.) |
| **Agentic** | Mode LLM yang menjalankan multi-step task secara otonom |
| **Token** | Unit pengukuran konsumsi LLM (1 token ≈ 0.75 kata) |
| **Quota** | Batas token per workspace per siklus billing |
| **Tool Calling** | Mekanisme LLM memanggil fungsi eksternal saat menjawab |
| **ReAct** | Pola agent: Reason + Act, iteratif hingga task selesai |
| **SSE** | Server-Sent Events — mekanisme streaming response ke browser |
| **Provider** | Penyedia LLM (OpenAI, Anthropic, Google, local) |
| **Ollama** | Runtime model lokal berbasis Go, mendukung banyak model GGUF/GGML via REST API OpenAI-compatible |
| **vLLM** | Framework Python untuk high-throughput inference model besar, mendukung PagedAttention |
| **llama.cpp** | Runtime C++ untuk model GGUF quantized, efisien di CPU/GPU edge |
| **GGUF** | Format file model terquantisasi, bisa dijalankan di llama.cpp dan Ollama |
| **Local-First** | Kebijakan routing gateway: model lokal selalu dicoba sebelum cloud provider |
| **Model Tiering** | Mekanisme otomatis downgrade ke model lebih kecil jika latensi/VRAM melewati threshold |
| **VRAM** | Video RAM — memori GPU tempat model lokal di-load; penentu utama model mana yang bisa dijalankan |

---

*Dokumen ini adalah living document. Revisi akan dicatat dengan versi dan tanggal di header.*

**Changelog:**
- v1.0.1 — Tambah spesifikasi model lokal lengkap (Tier 1 priority), local-first routing logic, model aliasing, GPU health endpoint, model tiering otomatis, risiko & mitigasi model lokal.

**Versi berikutnya:** PRD v1.1 — mencakup auth service integration spec dan admin dashboard spec.
