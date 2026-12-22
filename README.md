# Kanban Board untuk agent

[![CI](https://github.com/Rzq12/Kanban-Board/actions/workflows/ci.yml/badge.svg)](https://github.com/Rzq12/Kanban-Board/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/Rzq12/Kanban-Board?sort=semver)](https://github.com/Rzq12/Kanban-Board/releases)

Kanban board lokal untuk alur kerja "satu agent satu tiket". Ditulis dengan Go: satu binary menyajikan UI dan API, dan semua data tersimpan di satu file SQLite (`kanban.db`). Driver-nya pure Go, jadi tidak butuh cgo atau server database.

## Instalasi

Unduh arsip untuk OS-mu dari [halaman Releases](https://github.com/Rzq12/Kanban-Board/releases), ekstrak, lalu jalankan `kanban` (atau `kanban.exe`). Cocokkan arsipnya dengan `SHA256SUMS.txt` di rilis yang sama.

Dari source (butuh Go 1.26 atau lebih baru):

```powershell
go run .
```

Lalu buka http://127.0.0.1:8080. Opsi: `-addr 127.0.0.1:9000` untuk mengganti port, `-db path\ke\kanban.db` untuk memakai database lain, `-version` untuk melihat versi. Untuk membuat satu binary: `go build -o kanban.exe .`

### Penyimpanan

Data ada di tabel `workspaces`, `tickets`, `criteria`, dan `sessions`. Setiap perubahan hanya menulis tiket yang berubah dalam satu transaksi. Kalau penyimpanan gagal, request dijawab 500 dan board kembali ke isi database. Database hanya boleh dibuka oleh satu proses server.

### Backup

Jalankan dengan `-backup-dir path\ke\backup` untuk menyimpan satu salinan database per hari (`kanban-<tanggal>-<jam UTC>.db`). Yang disimpan 14 file terbaru; ubah dengan `-backup-keep`. File lain di folder itu tidak disentuh. Image Docker sudah menyalakannya di `/data/backup`.

Folder backup di disk atau volume yang sama melindungi dari salah edit dan database rusak, tapi tidak dari disk atau server yang hilang. Salin folder itu ke tempat lain secara berkala. File backup boleh disalin kapan saja, sedangkan `kanban.db` memakai mode WAL dan jangan disalin begitu saja saat server berjalan.

Memulihkan: hentikan server, hapus `kanban.db-wal` dan `kanban.db-shm` kalau ada, ganti `kanban.db` dengan file backup yang dipilih, lalu jalankan lagi.

Pindah dari v0.1/v0.2, yang masih memakai `data.json`. Hentikan server dulu, lalu jalankan sekali:

```powershell
kanban -db kanban.db -import data.json
```

Import hanya mau berjalan ke database yang belum berisi tiket.

### Docker

```sh
docker build -t kanban .
docker run -d -p 127.0.0.1:8080:8080 -v kanban-data:/data kanban
```

Di dalam container server mendengarkan di `0.0.0.0:8080` dan database ada di `/data/kanban.db` (backup di `/data/backup`), jadi pasang volume di `/data` supaya data tidak hilang. Board tetap tidak punya autentikasi: kalau dipasang di balik domain, lindungi dengan basic auth atau proteksi lain di reverse proxy.

Secara default server hanya mendengarkan di 127.0.0.1 dan tidak memakai autentikasi, jadi jangan diekspos ke jaringan tanpa proteksi (lihat bagian Docker).

## Alur kerja

- **Kolom**: Backlog, In Progress, Pending, Testing, Done. Kartu bisa di-drag antar kolom.
- **Tiket** berisi spec (hasil fase diskusi), acceptance criteria, label proyek, dan risk level.
- **Review gate**: tiket baru bisa masuk Done kalau semua acceptance criteria sudah dicentang. Tiket berisiko medium/high juga harus ditandai *Approved*. Aturan ini dicek di server, jadi agent tidak bisa melewatinya lewat API.
- **Sesi agent**: tiap tiket punya daftar sesi. Lead agent tidak punya parent, sedangkan sub-agent menunjuk parent-nya, misalnya Claude yang men-spawn Antigravity.
- **Deteksi stuck**: sesi berstatus `stuck`, atau sesi `running` tanpa heartbeat lebih dari 15 menit, ditandai di kartu dan di "notch" (pil status di atas board). Notifikasi browser muncul kalau izinnya diberikan dengan mengklik notch.

## API untuk agent

Agent melapor lewat HTTP biasa. Contoh dengan PowerShell:

```powershell
# Mulai sesi lead agent di sebuah tiket (tiket di Backlog otomatis pindah ke In Progress)
$s = Invoke-RestMethod -Method Post http://127.0.0.1:8080/api/tickets/<ticketId>/sessions -ContentType application/json -Body '{"agent":"claude","note":"implementasi"}'

# Sub-agent
Invoke-RestMethod -Method Post http://127.0.0.1:8080/api/tickets/<ticketId>/sessions -ContentType application/json -Body (@{agent="antigravity"; parentId=$s.id; note="UI"} | ConvertTo-Json)

# Heartbeat / update status (running, stuck, done, failed)
Invoke-RestMethod -Method Patch http://127.0.0.1:8080/api/sessions/$($s.id) -ContentType application/json -Body '{"note":"tes lulus","status":"done"}'

# Pindahkan tiket ke Testing
Invoke-RestMethod -Method Post http://127.0.0.1:8080/api/tickets/<ticketId>/move -ContentType application/json -Body '{"status":"testing"}'
```

| Method | Path | Fungsi |
|---|---|---|
| GET | `/api/state` | Semua workspace dan tiket |
| POST | `/api/workspaces` | `{name}` |
| POST | `/api/tickets` | Buat tiket |
| PUT | `/api/tickets/{id}` | Ubah tiket (sesi tidak ikut diubah) |
| DELETE | `/api/tickets/{id}` | Hapus tiket |
| POST | `/api/tickets/{id}/move` | `{status, order?}` |
| POST | `/api/tickets/{id}/sessions` | `{agent, parentId?, note?}` |
| PATCH | `/api/sessions/{id}` | `{status?, note?}`; panggilan kosong pun dihitung sebagai heartbeat |
| DELETE | `/api/sessions/{id}` | Hapus sesi |
| GET | `/api/version` | Versi server |
| POST | `/mcp` | Endpoint MCP (lihat di bawah) |

## MCP

Board ini juga server [MCP](https://modelcontextprotocol.io) dengan transport Streamable HTTP di `/mcp`. Agent seperti Claude Code bisa memakainya sebagai tool, tanpa merangkai request HTTP sendiri:

```powershell
claude mcp add --transport http kanban http://127.0.0.1:8080/mcp
```

| Tool | Fungsi |
|---|---|
| `get_board` | Workspace dan tiket, bisa difilter per workspace, project, atau status |
| `get_ticket` | Detail satu tiket beserta sesinya |
| `create_ticket` | Buat tiket dengan spesifikasi dan acceptance criteria |
| `update_ticket` | Ubah judul, project, spesifikasi, atau tambah kriteria |
| `set_criterion` | Centang atau batalkan satu acceptance criterion |
| `move_ticket` | Pindah kolom; Done tetap lewat review gate |
| `start_session` | Mulai sesi agent, `parentId` untuk sub-agent |
| `update_session` | Heartbeat, catatan, dan status sesi |

Agent hanya boleh mengubah tiket yang dicentang **Boleh dikerjakan AI** di board. Untuk tiket lain, semua tool yang mengubah data menjawab `tiket ini tidak boleh dikerjakan AI`; membaca tetap boleh. Tiket yang dibuat agent lewat `create_ticket` selalu tanpa centang ini.

Batasan yang disengaja: agent tidak bisa memberi approval, tidak bisa menurunkan risiko tiket, dan tidak bisa menghapus apa pun. Ketiganya hanya bisa dilakukan manusia di board. Request yang membawa header `Origin` dari situs lain ditolak (403).

Server ini belum punya autentikasi sendiri. Biarkan tetap di `127.0.0.1` dan akses dari mesin lain lewat SSH tunnel atau Tailscale, atau pasang di balik reverse proxy dengan basic auth (seperti yang dipakai AI runner di bawah).

## AI runner

Tiket yang dicentang **Boleh dikerjakan AI** dikerjakan otomatis oleh Claude Code. Tiket tanpa centang tidak disentuh: runner tidak mengambilnya, dan MCP menolak setiap perubahan dari agent.

- **Repo GitHub** (`owner/name`) di form menentukan tempat agent bekerja. Agent hanya commit secara lokal di sandbox. Setelah sandbox selesai, runner yang push branch `ai/<id>-<judul>` dan membuka PR, lalu tiket pindah ke Testing. Merge tetap kamu yang lakukan.
- Tanpa repo, agent menulis hasilnya (riset, dokumen, rencana) di tiket lalu memindahkannya ke Pending.
- Runner memeriksa board setiap menit dan mengerjakan satu tiket sekaligus, maksimal 60 menit per tiket.
- Setiap tiket dikerjakan di container sekali pakai (`runner/sandbox`) tanpa volume host, tanpa docker socket, dan tanpa capability.
- Batasan yang perlu kamu tahu:
  - Agent memegang kredensial basic auth board (di konfigurasi MCP-nya). Prompt melarangnya memakai REST API, tapi itu bukan penghalang teknis: agent yang terkecoh, misalnya oleh teks di tiket atau repo, bisa memakai REST untuk mengubah tiket lain.
  - Agent tidak memegang token GitHub sama sekali. Runner meng-clone repo di host lalu menyalinnya ke sandbox, dan runner pula yang push dan membuka PR. Jadi secara teknis agent tidak bisa push, merge, atau menghapus apa pun di GitHub.
  - Agent memegang token Claude dan bisa mengakses internet.
  - Tanpa aturan firewall di bawah, container juga bisa menjangkau layanan di host (database, panel admin).
- Mencabut centang di tengah jalan menghentikan container dalam ±1 menit.
- Tiket yang gagal atau dihentikan berakhir di Pending dengan catatan penyebabnya di sesi. Runner tidak mengulangnya sampai kamu memindahkannya kembali ke Backlog.

### Pemasangan (Linux, user yang ada di grup `docker`)

1. Token Claude: jalankan `claude setup-token` dan simpan hasilnya.
2. Token GitHub untuk runner (`GH_TOKEN`): sebaiknya [fine-grained PAT](https://github.com/settings/personal-access-tokens/new) yang hanya mencakup repo yang boleh disentuh agent, dengan izin *Contents* dan *Pull requests* read/write. Token ini hanya dipakai runner di host dan tidak pernah masuk ke sandbox.
3. Kalau tersedia (repo public, atau GitHub Pro), lindungi branch default. Ini tidak wajib lagi karena agent tidak memegang token tulis, tapi tetap berguna sebagai lapisan tambahan.
4. Batasi jaringan sandbox supaya tidak bisa menjangkau host dan jaringan privat (butuh root):

```sh
docker network create --opt com.docker.network.bridge.name=kanban-sb kanban-sandbox
sudo iptables -I INPUT -i kanban-sb -j DROP
sudo iptables -I DOCKER-USER -i kanban-sb -d 10.0.0.0/8,172.16.0.0/12,192.168.0.0/16,169.254.0.0/16 -j DROP
# simpan supaya bertahan setelah reboot, mis. dengan iptables-persistent
```

Lalu isi `SANDBOX_NETWORK=kanban-sandbox` di file env runner.
5. Pasang:

```sh
docker build -t kanban-sandbox:latest runner/sandbox
go build -o ~/.local/bin/kanban-runner ./runner
mkdir -p ~/.config/kanban-runner ~/.config/systemd/user
install -m 600 /dev/null ~/.config/kanban-runner/env   # isi: lihat di bawah
cp runner/kanban-runner.service ~/.config/systemd/user/
systemctl --user daemon-reload && systemctl --user enable --now kanban-runner
loginctl enable-linger "$USER"   # supaya tetap jalan tanpa login
```

Isi `~/.config/kanban-runner/env`:

```sh
BOARD_URL=https://kanban.example.com
BOARD_USER=...
BOARD_PASS=...
GH_TOKEN=github_pat_...   # hanya dipakai runner di host
CLAUDE_CODE_OAUTH_TOKEN=...
SANDBOX_NETWORK=kanban-sandbox
# opsional: SANDBOX_IMAGE=kanban-sandbox:latest TIMEOUT=60m POLL=60s
```

Log: `journalctl --user -u kanban-runner -f`.

## Kontribusi dan rilis

Alur branch, format commit, dan cara merilis ada di [CONTRIBUTING.md](CONTRIBUTING.md). Riwayat perubahan ada di [CHANGELOG.md](CHANGELOG.md).
