# Hasil validasi

Diperiksa pada 21 Desember 2026 di Linux amd64 dengan Go 1.26.12, compiler C,
dan PostgreSQL server 17.7. Semua koneksi pengujian menggunakan database lokal;
tidak ada request ke infrastruktur Principal nyata.

| Pemeriksaan | Hasil |
| --- | --- |
| `go build ./...` | Lulus, termasuk server PostgreSQL dan perintah migrasi. |
| `go vet -tags=integration ./...` | Lulus tanpa temuan. |
| `go test -race -count=10 ./...` | Lulus unit test docproc, httpapi, principal. |
| `TEST_DATABASE_URL=... go test -race -count=10 -tags=integration ./...` | Lulus seluruh unit test dan enam integration test PostgreSQL multikoneksi, diulang sepuluh kali. |
| `go run ./cmd/demo` | COMPLETED, SUCCESS 2, FAILED 0, done true. |
| HTTP server dengan PostgreSQL | Guard schema kosong, migrasi, health postgres, create, Submit gagal, callback identik, konflik event, retry, late FAILED, SUCCESS terminal: lulus. |
| Persistence | Batch tetap terbaca setelah pool dibuka ulang dan setelah server HTTP dimatikan lalu dijalankan kembali. |
| Graceful shutdown | SIGINT pada kedua proses server smoke test; exit code 0. |
| Bootstrap migrasi | Membuat seluruh tabel/view; eksekusi kedua menolak menimpa schema yang sudah ada. |
| Schema dan 14 statement SQL bernama | Lulus pada PostgreSQL WASM/PGlite 0.6.3. |

Integration test server nyata membuktikan:

1. Dua batch, total 40 dokumen, dan 32 pemanggilan ProcessDocument tambahan untuk ID
   yang sama berbagi maksimal tiga Submit aktif; setiap dokumen hanya sekali dikirim.
   Baris yang dikunci transaksi koneksi lain dilewati SKIP LOCKED dan bisa di-claim
   setelah lock dilepas.
2. Kegagalan terus-menerus menghasilkan tepat tiga Submit; percobaan keempat tidak
   terjadi. next_retry_at di masa depan menahan retry. RequestID tetap stabil dan
   error Submit/callback FAILED dari attempt lama tidak mengubah attempt baru.
3. Sebanyak 32 callback SUCCESS identik bersamaan dan satu callback sekuensial
   tambahan menghasilkan satu event. Konflik CallbackID ditolak. Late FAILED tidak
   mengubah SUCCESS. Kegagalan SQL saat update membatalkan insert callback.
4. Input invalid tidak membuat batch parsial. Constraint SQL yang sengaja dipicu
   setelah batch dan satu dokumen ditulis membuktikan rollback transaksi create.
   Counter nol, urutan ID stabil, sentinel missing-record, dan snapshot payload diuji.
5. Cancel setelah tiga Submit aktif menyisakan 17 PENDING dan tiga FAILED, tanpa
   PROCESSING tertinggal, tanpa Submit aktif, dan tanpa slot semaphore tertahan.
   Submit timeout menjadi FAILED dengan pesan deadline. Worker ditunggu sebelum
   ProcessBatch kembali.
6. ProcessBatch, HandleCallback, RetryFailed, dan GetBatchStatus berjalan bersamaan
   dengan pool multikoneksi. Hasil akhir 20 SUCCESS dan tidak ada laporan data race.

Test memakai channel/barrier dan atomic counter. Timer adalah batas deadlock atau
pemicu context deadline, bukan perkiraan urutan goroutine. Setiap integration test
membuat schema acak sendiri, lalu membersihkannya. Tag integration membutuhkan
TEST_DATABASE_URL; koneksi yang tidak tersedia menyebabkan kegagalan jelas.

GitHub Actions disediakan untuk menjalankan build, vet, dan race/integration test
dengan service PostgreSQL 17. Hasil lokal di atas terpisah dari status eksekusi CI.

Batas validasi:

- Docker Desktop, pgAdmin, dan script PowerShell tidak dijalankan di Linux ini.
  Alur endpoint, migrasi, SQL, dan persistence yang sama diperiksa langsung.
- Tidak ada pengujian deployment multi-instance atau Principal eksternal nyata.
- Recovery/reconciliation lease otomatis, autentikasi callback, pagination, serta
  scheduling backoff/jitter belum diimplementasikan.
