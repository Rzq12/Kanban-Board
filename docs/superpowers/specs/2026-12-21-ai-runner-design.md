# Desain: tiket dikerjakan AI secara otomatis

Tanggal: 2026-12-21. Status: menunggu persetujuan.

## Maksud

Begitu tiket baru dibuat di board dan dicentang **"Boleh dikerjakan AI"**, sebuah AI agent mengambil dan mengerjakannya tanpa disuruh. Tiket yang tidak dicentang tidak boleh disentuh agent sama sekali. Jenis pekerjaannya bebas ("semuanya"): kode, riset, dokumen, ops. Tapi agent tidak pernah menyentuh server produksi secara langsung.

## Tujuan

- Centang `aiAllowed` per tiket di form, default **tidak** dicentang. Hanya manusia (UI board) yang bisa mengubahnya.
- Tiket yang tidak dicentang ditolak oleh server untuk semua tool MCP yang mengubah data. Ini aturan di server, bukan sekadar prompt.
- Runner di VPS menemukan tiket baru dalam waktu ±1 menit lalu menjalankan agent.
- Setiap tiket dikerjakan di sandbox (container sekali pakai). Hasilnya PR di GitHub, atau catatan di sesi.
- Kalau centang dicabut di tengah jalan, agent dihentikan.

## Bukan tujuan

- Agent melakukan merge, deploy, approve, atau memindahkan tiket ke Done. Review gate tetap seperti sekarang.
- Banyak tiket dikerjakan paralel. Versi pertama mengerjakan satu tiket sekaligus.
- Memilih agent selain Claude Code (Hermes dan lain-lain). Bisa ditambah nanti.
- Membedakan identitas pemanggil REST API. Board belum punya akun, jadi aturan agent ditegakkan di jalur MCP. Lihat "Batasan".

## Anti-tujuan (gagal walaupun "jalan")

- Agent bisa menjangkau docker socket, Dokploy, database, atau file di host.
- Agent bisa push langsung ke `main`.
- Tiket yang tidak dicentang tetap tersentuh.
- Agent yang gagal atau macet membuat tiket diulang terus tanpa henti.

## Pendekatan yang dipertimbangkan

| | Pendekatan | Kelebihan / kekurangan |
|---|---|---|
| A | Agent langsung di VPS sebagai `ubuntu` | Bisa semuanya, tapi satu perintah salah bisa merusak aplikasi produksi yang ada di VPS yang sama |
| **B** | **Sandbox container per tiket, hasil berupa PR (dipilih)** | Kesalahan agent hanya berakhir jadi PR jelek. Tugas ops tidak dieksekusi, hanya dirancang |
| C | Sandbox secara default, akses VPS untuk tiket khusus | Paling fleksibel, tapi menambah jalur berisiko. Bisa jadi langkah berikutnya |

Pengguna memilih **B**.

Pemicu: runner memeriksa board setiap 60 detik (polling), bukan webhook. Board tidak perlu tahu soal runner, dan runner yang mati sebentar tidak membuat tiket hilang.

## Desain

### 1. Board (repo ini)

**Model.** `Ticket` mendapat dua field baru:
- `aiAllowed bool`, default `false`
- `repo string`, opsional, format `owner/name`, divalidasi dengan regex

Keduanya masuk migrasi SQLite sebagai kolom baru dengan nilai default, sehingga data lama tetap utuh.

**Form tiket.** Dua tambahan:
- Checkbox **"Boleh dikerjakan AI"** di dekat checkbox Approved.
- Input **"Repo GitHub"** (`owner/name`) di baris Workspace/Proyek.

Kartu tiket yang dicentang menampilkan badge kecil "AI".

**Penegakan di MCP.**
- Tool yang mengubah data (`update_ticket`, `set_criterion`, `move_ticket`, `start_session`, `update_session`) menolak tiket dengan `aiAllowed=false`. Pesannya: `tiket ini tidak boleh dikerjakan AI`.
- `get_board` dan `get_ticket` tetap bisa membaca semua tiket, dan menyertakan `aiAllowed` di hasilnya.
- `create_ticket` lewat MCP selalu membuat tiket dengan `aiAllowed=false`. Agent tidak bisa memberi izin untuk dirinya sendiri, sama seperti approval.
- `update_ticket` lewat MCP tidak bisa mengubah `aiAllowed`.

**REST.** `PUT /api/tickets/{id}` (dipakai UI) bisa mengubah `aiAllowed` dan `repo`.

### 2. Runner (`runner/`, binary Go terpisah di repo ini)

Runner berjalan di host sebagai systemd service user `ubuntu`, yang sudah ada di grup `docker`. Runner tidak di-deploy lewat Dokploy, karena butuh docker socket dan itu tidak boleh dimiliki board.

Setiap 60 detik runner menjalankan loop berikut:

1. **Baca board.** `GET /api/state` lewat `https://kanban.riezqidr.my.id` dengan Basic Auth.
2. **Hentikan pekerjaan yang dicabut.** Kalau ada container yang sedang jalan untuk tiket yang centangnya sudah dicabut, runner menjalankan `docker kill`, lalu menandai sesinya `failed` dengan catatan "dihentikan: izin AI dicabut".
3. **Pilih tiket.** Kalau tidak ada pekerjaan yang sedang jalan, runner memilih satu tiket dengan syarat: `aiAllowed=true`, `status=backlog`. Urutannya mengikuti posisi di kolom, lalu tanggal dibuat.
4. **Jalankan sandbox.** Runner menjalankan container untuk tiket itu (lihat bagian 3), dengan batas waktu **60 menit**.
5. **Bereskan setelah container selesai.**
   - Kalau masih ada sesi `running` milik tiket itu, sesi tersebut ditandai `failed`.
   - Kalau tiket belum pindah ke `testing` atau `pending`, runner memindahkannya ke `pending` dengan catatan penyebab (exit code, timeout).

**Aturan anti-ulang.** Runner hanya mengambil tiket yang ada di Backlog, dan setiap tiket yang pernah diambil selalu berakhir di Testing atau Pending. Jadi tiket yang gagal tidak akan diambil lagi sampai manusia memindahkannya kembali ke Backlog.

Runner adalah komponen tepercaya di host: untuk membaca dan membereskan tiket ia memakai REST API, bukan MCP, jadi tidak terkena penolakan `aiAllowed`.

**Konfigurasi.** Disimpan di file env `~/.config/kanban-runner/env` dengan mode 600:
- `BOARD_URL`, `BOARD_USER`, `BOARD_PASS`
- `GH_TOKEN`
- `CLAUDE_CODE_OAUTH_TOKEN`
- `SANDBOX_IMAGE`, `TIMEOUT`

Log ke journald.

### 3. Sandbox (`runner/sandbox/Dockerfile`)

**Image.** Debian slim berisi git, gh, Node (untuk Claude Code), Go, Python, dan build-essential. Berjalan sebagai user non-root.

**`docker run`.**
- `--rm`, `--memory 4g`, `--cpus 2`, `--pids-limit 512`
- Tanpa volume host dan tanpa docker socket
- Jaringan bridge biasa, karena butuh internet untuk Anthropic API, GitHub, dan registry paket

**Isi env.** `TICKET_ID`, `REPO`, MCP URL beserta header Basic Auth, `GH_TOKEN`, `CLAUDE_CODE_OAUTH_TOKEN`.

**Entrypoint.**

1. **Kalau `REPO` diisi:**
   - `gh repo clone`
   - buat branch `ai/<ticketId>-<slug-judul>`
2. **Tulis konfigurasi MCP.** `.mcp.json` diarahkan ke board, hanya dengan server `kanban`.
3. **Jalankan agent.** `claude -p "<prompt>" --permission-mode bypassPermissions --mcp-config ...`. Izin dilonggarkan karena batas keamanannya adalah container itu sendiri.
4. **Isi prompt untuk agent:**
   - Panggil `get_ticket`, lalu `start_session` dengan agent `claude`.
   - Kerjakan spec. Kirim `update_session` setiap ±5 menit, atau setiap langkah besar.
   - Centang acceptance criteria yang benar-benar terpenuhi.
   - **Ada repo:** commit, push branch, buka PR dengan template repo dan tautan ke tiket. Lalu `move_ticket` ke `testing`, dan tulis URL PR di catatan sesi.
   - **Tanpa repo** (riset, dokumen, rencana ops): tulis hasilnya di catatan sesi atau di spec lewat `update_ticket`, lalu pindah ke `pending` supaya manusia meninjau.
   - **Kalau butuh akses server, kredensial, atau keputusan manusia:** jangan diakali. Tulis apa yang dibutuhkan, lalu pindahkan tiket ke `pending`.
   - Jangan merge, jangan push ke branch default.

### 4. Pengaman di GitHub

- `GH_TOKEN` berupa **fine-grained PAT** yang hanya mencakup repo yang dipilih pengguna, dengan izin Contents (read/write) dan Pull requests (read/write). Tanpa izin administration atau workflows. Daftar repo di PAT inilah allowlist-nya.
- `main` diproteksi. Kanban-Board sudah punya proteksi. Repo lain yang dimasukkan ke PAT juga perlu diproteksi supaya push langsung ke `main` ditolak.

## Batasan

- Board tidak membedakan manusia dan agent di jalur REST. Agent yang sengaja memakai REST (bukan MCP) bisa mengubah `aiAllowed`. Mitigasinya: sandbox hanya diberi konfigurasi MCP dan prompt yang melarang REST, dan semua aksi tercatat di sesi. Penegakan penuh butuh token terpisah untuk agent. Itu di luar cakupan versi ini.
- Agent memakai kuota langganan Claude milik pengguna lewat `claude setup-token`. Satu tiket sekaligus dan timeout 60 menit membatasi pemakaiannya.

## Diputuskan oleh builder (Claude), bisa dikoreksi

- Polling 60 detik, satu tiket sekaligus, timeout 60 menit, batas container 4 GB RAM / 2 CPU.
- Runner berupa binary Go terpisah (`runner/`) di repo ini, dijalankan lewat systemd di host.
- Field `repo` di tiket. Tiket tanpa repo dikerjakan dalam mode "catatan saja".
- Tiket yang selesai atau gagal berakhir di Testing atau Pending, tidak pernah diulang otomatis.
- Format nama branch `ai/<ticketId>-<slug>`.

## Langkah penyiapan oleh pengguna

1. Jalankan `claude setup-token` di VPS, lalu simpan tokennya di file env runner.
2. Buat fine-grained PAT GitHub untuk repo-repo yang boleh disentuh agent.
3. Aktifkan proteksi `main` di repo-repo tersebut.

## Pengujian

- **Board:** unit test untuk penolakan MCP saat `aiAllowed=false`, `create_ticket` via MCP yang selalu `false`, validasi `repo`, dan migrasi kolom baru.
- **Runner:** test pemilihan tiket, kill saat izin dicabut, dan pembersihan sesi setelah container keluar. Docker dan board di-mock lewat interface.
- **Uji end-to-end manual:**
  - tiket kecil di repo uji (misalnya `Rzq12/test123`) sampai menghasilkan PR
  - tiket tanpa centang yang tidak tersentuh
  - pencabutan centang di tengah jalan

## Perubahan 2026-12-21: sandbox tanpa token tulis (disetujui pengguna, opsi A)

**Kenapa.** Di GitHub, izin push dan izin merge adalah izin yang sama (*Contents: write*). Branch protection tidak tersedia untuk repo private di akun gratis, dan mewajibkan approval juga akan mengunci merge oleh pemilik repo sendiri. Jadi agent yang memegang token tulis selalu bisa merge atau push ke `main`.

**Yang berubah.**

- **Sandbox hanya menerima token read-only.** `GH_READ_TOKEN` (fine-grained, *Contents: read*) diteruskan dengan nama ke container dan dipakai sebagai `GH_TOKEN` di dalamnya. Token tulis (`GH_TOKEN` runner) tidak pernah masuk ke container.
- **Agent hanya commit secara lokal** di branch kerja, lalu menulis judul dan deskripsi PR di `/work/out/pr.md`. Baris pertama adalah judul, sisanya deskripsi.
- **Entrypoint membuat bundle.** Setelah Claude selesai, entrypoint membuat `/work/out/repo.bundle` dari branch kerja, tapi hanya kalau ada commit baru dibanding branch default. Exit code Claude dipertahankan.
- **Runner mengambil hasil dari container.** Container tidak lagi `--rm`. Setelah container keluar, runner menyalin `/work/out` lewat `docker cp`, lalu menghapus container.
- **Runner menerbitkan PR**, tapi hanya kalau run selesai normal (exit 0, tidak timeout, izin tidak dicabut) dan bundle-nya ada:
  - push branch dari bundle dengan token tulis, lewat credential helper yang membaca token dari env, jadi token tidak muncul di argumen proses
  - buka PR dengan `gh pr create`
  - catat URL PR di sesi baru bernama `kanban-runner`
  - pindahkan tiket ke `testing` kalau belum ada di sana
- **Kalau push atau PR gagal,** tiket diparkir di `pending` dengan catatan penyebabnya.
- **Tanpa bundle** (tidak ada perubahan, atau tiket tanpa repo), alurnya tetap seperti sebelumnya.
- **Env runner:**
  - `GH_TOKEN`: fine-grained, *Contents* dan *Pull requests* read/write. Hanya dipakai runner.
  - `GH_READ_TOKEN`: fine-grained, *Contents* read-only. Untuk sandbox.
  - Keduanya dibatasi ke repo yang sama.

Dengan ini agent secara teknis tidak bisa push, merge, atau menghapus apa pun di GitHub. Branch protection tetap disarankan kalau tersedia, tapi bukan lagi pengaman utama.

**Revisi (masih 2026-12-21).** Pengguna memilih memakai token GitHub yang sudah ada (classic PAT dengan scope luas) dan tidak membuat token read-only. Supaya token itu tidak masuk ke sandbox, runner yang meng-clone repo di host (lewat credential helper, jadi token tidak tersimpan di clone), lalu menyalinnya ke `/work/repo` dengan `docker cp --archive` sebelum container dijalankan (`docker create`, lalu `docker start --attach`). Sandbox tidak menerima token GitHub apa pun, dan `GH_READ_TOKEN` tidak dipakai.

## Perubahan 2026-12-22: revisi PR

**Kenapa.** Tiket yang dikembalikan ke Backlog dikerjakan ulang dari branch default. Push-nya ditolak karena branch `ai/...` yang lama masih ada, jadi hasil kerja agent hilang.

**Yang berubah.**

- **Runner menyiapkan branch sebelum sandbox jalan.** Runner mencari branch `ai/<ticketId>` atau `ai/<ticketId>-*` di repo tiket. Pencocokan memakai id, karena judul tiket bisa berubah.
  - Ada PR terbuka: job memakai branch PR itu. Setelah selesai, runner hanya push, tidak membuka PR baru.
  - Tidak ada PR terbuka tapi nama branch-nya terpakai (PR sudah di-merge atau ditutup): job memakai nama baru dengan akhiran `-2`, `-3`, dan seterusnya.
  - Pencarian gagal: tiket diparkir di Pending dengan catatan penyebabnya.
- **Review diteruskan sebagai file.** Runner menulis komentar PR ke `/work/pr-feedback.md` di sandbox, di luar repo supaya tidak ikut ter-commit. Sandbox tetap tidak menerima token GitHub.
- **Hanya komentar tepercaya.** Di repo publik siapa pun bisa berkomentar, dan agent bertindak berdasarkan isi file itu. Jadi hanya komentar dengan `authorAssociation` `OWNER`, `MEMBER`, atau `COLLABORATOR` yang diteruskan. PR dari fork diabaikan. Thread yang sudah resolved dilewati.
- **Hanya menambah commit.** Runner tidak pernah force push, jadi riwayat PR yang sudah direview tidak berubah.
