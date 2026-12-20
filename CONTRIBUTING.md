# Panduan kontribusi

## Alur kerja: GitHub Flow

- `main` selalu dalam keadaan siap rilis dan diproteksi. Jangan commit langsung ke `main`.
- Setiap perubahan dibuat di branch pendek dari `main`, lalu digabung lewat Pull Request setelah CI hijau.
- PR digabung dengan **squash merge**, jadi judul PR menjadi pesan commit di `main`.

### Nama branch

| Awalan | Untuk |
|---|---|
| `feat/` | fitur baru, misalnya `feat/label-filter` |
| `fix/` | perbaikan bug, misalnya `fix/drag-order` |
| `docs/` | dokumentasi |
| `refactor/`, `test/`, `ci/`, `chore/` | sesuai jenis perubahannya |

```powershell
git switch main
git pull
git switch -c feat/label-filter
# ...kerjakan, commit...
git push -u origin feat/label-filter
gh pr create --fill
```

Sebelum push, rapikan branch dengan `git fetch origin` lalu `git rebase origin/main`. Rebase hanya untuk branch milikmu sendiri yang belum dipakai orang lain.

## Pesan commit: Conventional Commits

Format: `<type>(<scope>): <subject>`, misalnya `fix(api): tolak parent session dari tiket lain`.

Type yang dipakai: `feat`, `fix`, `docs`, `style`, `refactor`, `perf`, `test`, `build`, `ci`, `chore`, `revert`. Perubahan yang merusak kompatibilitas ditandai dengan `!` (`feat(api)!: ...`) atau footer `BREAKING CHANGE:`.

Aktifkan template commit sekali per clone:

```powershell
git config commit.template .gitmessage
```

CI akan menolak PR yang judulnya tidak mengikuti format ini.

## Cek lokal sebelum push

```powershell
gofmt -l .
go vet ./...
go test ./...
```

CI menjalankan hal yang sama, ditambah `go test -race`, `govulncheck`, dan build untuk Linux, Windows, dan macOS.

## Versioning dan rilis

Proyek ini memakai [Semantic Versioning](https://semver.org/lang/id/) dengan tag `vMAJOR.MINOR.PATCH`:

- **PATCH** (`v0.1.1`): perbaikan bug saja.
- **MINOR** (`v0.2.0`): fitur baru yang tetap kompatibel.
- **MAJOR** (`v1.0.0`): perubahan yang merusak API atau skema database tanpa migrasi otomatis.

Selama masih `0.x`, API dianggap belum stabil.

Cara merilis:

1. Pindahkan isi `[Unreleased]` di `CHANGELOG.md` ke bagian versi baru, misalnya `## [0.2.0] - 2027-01-15`, lalu perbarui tautan di bawah file.
2. Gabungkan perubahan itu ke `main` lewat PR (`chore(release): v0.2.0`).
3. Buat dan push tag beranotasi dari `main`:

   ```powershell
   git switch main
   git pull
   git tag -a v0.2.0 -m "v0.2.0"
   git push origin v0.2.0
   ```

4. Workflow **Release** lalu memastikan CHANGELOG punya entri versi itu, menjalankan test, membangun binary untuk lima platform, dan menerbitkan GitHub Release beserta `SHA256SUMS.txt`. Tag dengan akhiran seperti `v0.2.0-rc.1` diterbitkan sebagai pre-release.

Tag yang sudah di-push jangan dihapus atau dipindah. Kalau ada kesalahan, rilis versi PATCH berikutnya.
