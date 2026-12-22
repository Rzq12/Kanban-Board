# Changelog

Semua perubahan penting dicatat di sini. Formatnya mengikuti [Keep a Changelog](https://keepachangelog.com/id/1.1.0/), dan proyek ini memakai [Semantic Versioning](https://semver.org/lang/id/).

## [Unreleased]

### Security

- REST API menolak request tulis yang dikirim browser dari situs lain (403). Sebelumnya, situs lain bisa membuat tiket bercentang **Boleh dikerjakan AI** memakai login basic auth yang tersimpan di browser. Agent dan skrip tidak terpengaruh.
- Approval dibatalkan kalau agent mengubah judul, spesifikasi, kriteria, atau risiko tiket lewat `update_ticket`, jadi perubahan setelah approval harus dilihat manusia lagi.

### Fixed

- Menyimpan form tiket yang sudah lama terbuka tidak lagi menimpa perubahan yang masuk sesudahnya, misalnya mengembalikan tiket dari Testing ke Backlog. `PUT /api/tickets/{id}` menerima `updatedAt` dan menjawab 409 kalau tiketnya sudah berubah; form lalu mengambil versi terbaru tanpa membuang isianmu.

### Changed

- Sandbox AI runner tidak lagi menerima token GitHub. Runner meng-clone repo di host dan menyalinnya ke sandbox; agent hanya commit secara lokal, lalu runner yang push branch `ai/...` dan membuka PR.

### Added

- Centang **Boleh dikerjakan AI** dan field **Repo GitHub** di tiket. Tanpa centang, semua tool MCP yang mengubah data menolak tiket itu; `create_ticket` lewat MCP selalu membuat tiket tanpa centang. Database v0.3.0 dimigrasikan otomatis (skema v2).
- `runner/`: AI runner yang mengerjakan tiket bercentang satu per satu di sandbox Docker, lalu membuka PR dan memindahkan tiket ke Testing (atau Pending kalau gagal atau butuh manusia).
- `Dockerfile` (multi-stage, image distroless nonroot) untuk menjalankan board di container. Server mendengarkan di `0.0.0.0:8080` dan menyimpan database di volume `/data`.

## [0.3.0] - 2026-12-20

### Changed

- **Breaking:** penyimpanan pindah dari `data.json` ke SQLite (`kanban.db`, driver pure Go `modernc.org/sqlite`). Flag `-data` diganti `-db`. Setiap perubahan hanya menulis tiket yang berubah, dalam satu transaksi. Kalau penyimpanan gagal, request mendapat 500 dan memori kembali ke isi database.
- Versi Go minimum naik dari 1.22 ke 1.26, karena driver SQLite membutuhkannya.

### Added

- Flag `-import data.json` untuk memindahkan data dari v0.1/v0.2 ke database kosong.

## [0.2.0] - 2026-12-20

### Added

- Endpoint MCP di `/mcp` (Streamable HTTP, JSON-RPC 2.0) dengan tool `get_board`, `get_ticket`, `create_ticket`, `update_ticket`, `set_criterion`, `move_ticket`, `start_session`, dan `update_session`. Agent tidak bisa memberi approval, menurunkan risiko, atau menghapus data lewat MCP.

## [0.1.0] - 2026-12-20

### Added

- Kanban board lokal dengan kolom Backlog, In Progress, Pending, Testing, dan Done, plus drag & drop.
- Tiket dengan spec, acceptance criteria, label proyek, risk level, dan approval.
- Review gate di server: Done butuh semua acceptance criteria terpenuhi, dan risk medium/high butuh approval.
- Sesi agent per tiket, dengan sub-agent bertingkat.
- Deteksi sesi stuck (status `stuck` atau tanpa heartbeat 15 menit), notch status, dan notifikasi browser.
- Workspace dan tampilan Sessions.
- HTTP API untuk agent: tiket, perpindahan kolom, sesi, dan heartbeat.
- Endpoint `/api/version` dan flag `-version`.

[Unreleased]: https://github.com/Rzq12/Kanban-Board/compare/v0.3.0...HEAD
[0.3.0]: https://github.com/Rzq12/Kanban-Board/compare/v0.2.0...v0.3.0
[0.2.0]: https://github.com/Rzq12/Kanban-Board/compare/v0.1.0...v0.2.0
[0.1.0]: https://github.com/Rzq12/Kanban-Board/releases/tag/v0.1.0
