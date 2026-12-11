# Panduan Migrasi & Semantic Versioning (SemVer)

Dokumen ini mengatur kebijakan kompatibilitas **Yggdrasil Engine** menjelang `v1.0.0`.

---

## 1. Aturan Semantic Versioning (`MAJOR.MINOR.PATCH`)
- **`MAJOR` (`v1.x` → `v2.x`):** Perubahan breaking pada API publik `kernel/`, kontrak Protobuf, atau penghapusan kolom/tabel fase *contract*.
- **`MINOR` (`v1.0` → `v1.1`):** Penambahan fitur baru yang backwards-compatible, field Protobuf additive, dan migrasi SQL expand-only.
- **`PATCH` (`v1.0.0` → `v1.0.1`):** Perbaikan bug dan patch keamanan tanpa perubahan kontrak.

## 2. Kebijakan Migrasi Database (`K3` Expand/Contract)
1. **Expand-only di rilis aktif:** Semua file `migrations/core/*.sql` hanya boleh menambah tabel, kolom nullable/default, index, atau constraint baru secara aman.
2. **Dilarang `DROP` / `RENAME` langsung** pada kolom atau tabel yang masih dibaca oleh binary versi sebelumnya (untuk mendukung *zero-downtime rolling upgrade* di mode HA).
3. **Verifikasi wajib:** Setelah mengubah `sql/queries/` atau `proto/`, jalankan `sqlc diff` dan `buf breaking --against '.git#branch=main'`.

## 3. Upgrade Checklist
1. Ambil backup terverifikasi (`ygg db backup` atau `/admin/backups`).
2. Jalankan migrasi SQL (`ygg migrate`).
3. Deploy binary/image container baru (`deploy/docker/Dockerfile` atau `deploy/helm/yggdrasil/`).
4. Verifikasi `/healthz` dan `/readyz` mengembalikan `200 OK`.
