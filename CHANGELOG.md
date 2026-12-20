# Changelog

Semua perubahan penting dicatat di sini. Formatnya mengikuti [Keep a Changelog](https://keepachangelog.com/id/1.1.0/), dan proyek ini memakai [Semantic Versioning](https://semver.org/lang/id/).

## [Unreleased]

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

[Unreleased]: https://github.com/Rzq12/Kanban-Board/compare/v0.1.0...HEAD
[0.1.0]: https://github.com/Rzq12/Kanban-Board/releases/tag/v0.1.0
