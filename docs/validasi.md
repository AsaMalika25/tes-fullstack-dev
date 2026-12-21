# Hasil validasi

Diperiksa pada 21 Desember 2026 di Linux amd64 dengan Go 1.26.12 dan compiler C.
Hasil ini merupakan pengujian implementasi yang disertakan, bukan klaim pengujian
pada infrastruktur Principal nyata.

| Pemeriksaan | Hasil |
| --- | --- |
| go build ./... | Lulus untuk semua paket. |
| go vet ./... | Lulus tanpa temuan. |
| go test -race -count=10 ./... | Lulus untuk docproc, httpapi, dan principal. |
| Demo terminal | Berakhir COMPLETED, SUCCESS 2, FAILED 0, done true. |
| HTTP server nyata | Create, penolakan pertama, callback duplikat, retry, SUCCESS, late FAILED, process ulang: lulus. |
| Graceful shutdown | SIGINT setelah smoke test; proses keluar dengan exit code 0. |
| SQL schema dan 14 statement bernama | Lulus di PostgreSQL 19 WASM/PGlite 0.6.3. |

Pengukuran coverage untuk pengujian race sepuluh kali:

- internal/docproc: 90,4% statement.
- internal/httpapi: 88,3% statement.
- internal/principal: 62,1% statement pada pengukuran per paket.
- cmd/demo dan cmd/server diperiksa lewat eksekusi langsung, bukan unit test pada
  package main; coverage unit test kedua paket tersebut 0%.

Benchmark ProcessBatch20 pada satu eksekusi:

```text
BenchmarkProcessBatch20-9   18708   62479 ns/op   26087 B/op   277 allocs/op
```

Benchmark mencakup pembuatan repository/service, pembuatan batch 20 dokumen, dan
ProcessBatch dengan Principal mock yang langsung menerima request. Angka itu
tidak memasukkan latensi jaringan atau callback, dan bukan ukuran throughput
produksi. Angka akan berubah mengikuti mesin dan beban saat pengujian.

Pengujian SQL memeriksa pembuatan tabel/view/index, daftar stabil, counter nol,
claim, retry, batas attempt, backoff yang belum jatuh tempo, insert callback
idempotent, transaksi callback, rollback pada konflik event, fencing FAILED lama,
SUCCESS terminal, serta kandidat lease kedaluwarsa. Pemeriksaan dapat diulang
melalui npm ci dan npm test di db/tests.

Batas validasi:

- PGlite dipakai dalam satu sesi; ini bukan uji integrasi PostgreSQL multikoneksi
  dan tidak membuktikan perilaku SKIP LOCKED di bawah contention server nyata.
- Repository PostgreSQL dan job rekonsiliasi otomatis belum diimplementasikan.
- Script PowerShell disediakan untuk penggunaan Windows, tetapi tidak dieksekusi
  di lingkungan Linux pengujian ini. Alur HTTP yang sama diperiksa melalui client
  lokal dan melalui unit test Go.
- Tidak ada request ke layanan Principal eksternal nyata selama pengujian.
