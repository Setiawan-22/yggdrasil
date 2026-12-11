# Backup & Disaster Recovery (DR)

Panduan operasional backup, verifikasi checksum, retensi, dan restore untuk **Yggdrasil Engine** (`kernel/backup` + `ygg db`).

---

## 1. Mekanisme Backup
- Arsip database dibuat menggunakan `pg_dump -Fc` (PostgreSQL custom format) ke berkas sementara, dihitung checksum **SHA-256**, lalu diunggah ke `StorageDriver` (`core.backup_runs`).
- Pemangkasan otomatis (`retention_count`) menghapus arsip terlama secara deterministik (`ORDER BY created_at DESC, id DESC`).
- Hak akses UI/RPC dibatasi ketat hanya untuk `super_admin` (`core.admin.backup.manage`) dan menolak sesi impersonasi.

## 2. Backup & Restore via CLI (`ygg db`)
```bash
# Backup manual ke file lokal
ygg db backup --dsn "$YGG_DATABASE_URL" --out backups/ygg-manual.dump

# Restore terverifikasi SHA-256 (wajib --confirm)
ygg db restore --dsn "$Ygg_DATABASE_URL" --file backups/ygg-manual.dump --sha256 <hex> --confirm
```

## 3. Backup & Restore via Admin Console (`/admin/backups`)
1. Masuk sebagai `super_admin` → buka **Admin → Backup & Restore**.
2. Konfigurasikan jadwal cron (mis. `0 2 * * *`), jumlah retensi (`7`), dan prefix penyimpanan.
3. Klik **Trigger Backup Now** untuk membuat snapshot langsung.
4. Untuk restore, klik **Restore** pada run berstatus `completed` lalu ketik `RESTORE` pada dialog konfirmasi. Server otomatis memverifikasi SHA-256 arsip sebelum menjalankan `pg_restore --clean --if-exists --no-owner`.

## 4. Uji Pemulihan Berkala
- Lakukan uji restore ke database staging minimal sebulan sekali.
- Simpan `YGG_VAULT_MASTER_KEY` di secret manager terpisah dari database backup agar arsip terenkripsi/Vault tetap dapat dipulihkan.
