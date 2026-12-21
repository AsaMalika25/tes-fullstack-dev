# Bulk Document Service - Go Coding Test

Layanan Go untuk mengirim dokumen ke Principal, membatasi request aktif secara
global per service, menerima callback, dan melakukan retry secara aman.

**Demo terminal (penyimpanan memori):**

```sh
go version
go run ./cmd/demo
```

Hasil akhirnya `COMPLETED`, `SUCCESS: 2`, dan `done: true`. Satu kegagalan
simulasi pada INV-002 memang disengaja agar alur retry terlihat.

Panduan dari instalasi sampai mencoba API ada di
[docs/panduan-pemula.md](docs/panduan-pemula.md). Jawaban esai ada di
[docs/answers.md](docs/answers.md).

Dua skenario JSON untuk demonstrasi normal dan batas retry tersedia dalam
[panduan examples](examples/README.md), lengkap dengan perintah Windows CMD dan hasil yang diharapkan.

## Kebutuhan dan perintah

- Go 1.23 atau lebih baru; gunakan rilis Go stabil yang masih didukung.
- Driver PostgreSQL: `pgx/v5` melalui `database/sql`; dependensi dikunci di `go.mod` dan `go.sum`.
- Race detector membutuhkan CGO dan compiler C yang sesuai platform. Pengguna
  Windows dapat menjalankan pemeriksaan race melalui WSL dengan GCC.
- Server memakai **PostgreSQL secara default**, membutuhkan `DATABASE_URL` dan schema yang sudah diterapkan.
- `cmd/demo` tetap memakai memori. Untuk HTTP demo tanpa database, pilih `STORAGE=memory` secara eksplisit.

```sh
go build ./...
go vet ./...
go test ./...
go test -race -count=10 ./...
go test ./internal/docproc -run '^$' -bench . -benchmem
go run ./cmd/server # setelah menyiapkan PostgreSQL di bawah
```

Server lokal: `http://127.0.0.1:8080/health`. Tekan Ctrl+C untuk shutdown;
request yang sedang berjalan menerima cancellation, lalu server menunggu handler
selesai. Data PostgreSQL bertahan setelah proses berhenti. `cmd/demo` dan `cmd/server`
adalah dua program terpisah; demo tidak menulis ke database server.

## Menjalankan PostgreSQL dan server

Panduan lengkap PowerShell, PostgreSQL lokal/pgAdmin, dan Docker tersedia di
[docs/postgresql.md](docs/postgresql.md). Cara cepat dengan Docker Compose:

```sh
cp .env.example .env
# Ganti password lokal di .env dan samakan nilai pada DATABASE_URL.
docker compose up -d --wait postgres
# Ekspor DATABASE_URL dari .env ke shell; Go tidak otomatis membaca file .env.
export DATABASE_URL='postgres://bulk:change-this-local-password@127.0.0.1:5432/bulk_documents?sslmode=disable'
go run ./cmd/migrate # sekali pada database kosong
go run ./cmd/server
```

`GET /health` menampilkan `storage: postgres` dan memeriksa koneksi database.
`DATABASE_URL` kosong atau database tidak dapat dihubungi membuat startup gagal.
Untuk demo HTTP sementara: `STORAGE=memory go run ./cmd/server`.

## Struktur proyek

```text
cmd/demo/main.go               Demo otomatis di terminal
cmd/server/main.go             HTTP server PostgreSQL dan graceful shutdown
cmd/migrate/main.go            Bootstrap schema pada database kosong
internal/docproc/model.go      Model, interface, konstanta, sentinel error
internal/docproc/service.go    Enam fungsi utama dan pembatas request
internal/docproc/memory.go     Repository demo atomik dengan mutex
internal/docproc/postgres.go   Repository PostgreSQL: transaksi dan SKIP LOCKED
internal/docproc/postgres_integration_test.go  Uji PostgreSQL multikoneksi
internal/docproc/*_test.go     Unit test, concurrency test, benchmark
internal/httpapi/              Endpoint, validasi JSON, HTTP test
internal/principal/            Principal simulasi dan HTTP client
db/schema.sql                 Tabel, constraint, index, view progres
db/queries.sql                Delapan jawaban query dan query tambahan
db/tests/                     Pemeriksaan SQL opsional dengan PostgreSQL WASM
docs/answers.md               Esai transaksi dan performance
docs/panduan-pemula.md         Penjelasan langkah demi langkah
docs/validasi.md               Hasil dan batas validasi
docs/postgresql.md             Instalasi, koneksi, migrasi, dan pengujian
compose.yaml                  PostgreSQL lokal dengan volume persisten
.env.example                  Contoh konfigurasi (tanpa kredensial nyata)
examples/                     Contoh body JSON
scripts/demo-http.ps1          Demo HTTP otomatis untuk PowerShell
```

## Fungsi dan kontrak

| Fungsi | Perilaku |
| --- | --- |
| `CreateBatch(ctx, batchNo, docs)` | Menyimpan seluruh batch secara atomik; status input direset ke PENDING, attempt 0. |
| `ProcessBatch(ctx, batchNo)` | Mengirim snapshot dokumen PENDING lewat maksimal tiga worker lokal, dengan semaphore bersama. Menunggu semua worker selesai. |
| `ProcessDocument(ctx, documentID)` | Mengambil slot global, claim atomik, menaikkan attempt, lalu Submit tanpa menahan lock database/mutex. Dokumen selain PENDING dilewati. |
| `HandleCallback(ctx, cb)` | Menyimpan event dan mengubah dokumen dalam satu transaksi/critical section. Duplikat identik adalah no-op. |
| `RetryFailed(ctx, batchNo)` | FAILED dengan attempt < 3 menjadi PENDING. Mengembalikan jumlah; **tidak otomatis mengirim ulang**. |
| `GetBatchStatus(ctx, batchNo)` | Menghitung snapshot konsisten, termasuk status berjumlah nol dan flag Done. |

`Submit` yang mengembalikan nil berarti **diterima**, belum berarti SUCCESS.
Callback menentukan hasil final. Kegagalan Submit menghasilkan FAILED dan error
yang bisa diperiksa dengan `errors.Is`. ProcessBatch tetap mencoba dokumen lain
dan menggabungkan error dengan `errors.Join`.

## Keputusan desain dan edge cases

1. **Satu Service untuk satu instance.** Semua handler berbagi semaphore kapasitas
   tiga. Membuat Service baru per request akan membatalkan jaminan global ini.
   Batas lintas beberapa instance memerlukan koordinasi tambahan di luar tugas.
2. **Slot didapat sebelum claim.** Dokumen yang masih menunggu slot tetap PENDING
   ketika context dibatalkan. Claim menaikkan attempt bahkan jika jaringan belum
   sempat mengirim; batas dihitung sebagai percobaan yang di-claim.
3. **Timeout per Submit: 5 detik.** Client harus mematuhi context. Pada cancel/error,
   cleanup memakai context terpisah yang dibatasi 2 detik; FAILED masih dapat
   di-retry bila belum mencapai batas. Tidak ada goroutine detached untuk Submit.
4. **Attempt sebagai fencing token.** Error dari percobaan lama tidak dapat
   mengubah percobaan lebih baru. Callback FAILED yang membawa `attempt_count`
   juga harus cocok dengan attempt aktif. Nilai 0 mendukung kontrak awal, tetapi
   tidak dapat membedakan kegagalan dari percobaan lama; integrasi nyata sebaiknya
   selalu mengirim nomor attempt.
5. **SUCCESS menang.** Callback SUCCESS yang valid dapat menyelesaikan dokumen
   meskipun request sebelumnya dilaporkan gagal. SUCCESS dari attempt lama juga
   diterima. Bahkan PENDING setelah RetryFailed boleh menjadi SUCCESS, sebab
   dokumen itu sudah pernah dikirim. Dokumen baru dengan attempt 0 menolak callback.
6. **Idempotency event.** CallbackID unik secara global untuk satu Principal.
   Event identik berulang mendapat sukses tanpa menambah record. ID sama dengan
   isi berbeda mendapat ErrCallbackConflict/HTTP 409. Event valid yang diabaikan
   karena SUCCESS atau attempt lama tetap dicatat untuk audit.
7. **Tidak ada lock saat I/O.** Dokumen yang dikirim merupakan deep copy, sehingga
   payload yang dikembalikan ke pemanggil tidak membocorkan state internal.
8. **BatchNo duplikat adalah error jelas**, bukan membuat batch baru. Batch kosong,
   document_no duplikat dalam batch, dan JSON tidak valid ditolak. ID dokumen boleh
   disediakan lewat fungsi Go untuk test; endpoint HTTP membuat ID sendiri.
9. **ID PostgreSQL dibuat database.** BIGSERIAL dikembalikan sebagai string angka pada JSON.
   Jangan isi `Document.ID` saat CreateBatch dengan adapter PostgreSQL; gunakan ID dari response
   untuk callback. Adapter memori tetap menerima ID buatan pemanggil untuk test.
10. **Status dihitung dari dokumen.** PENDING berarti belum ada attempt; IN_PROGRESS
   berarti masih ada pekerjaan/callback/retry; COMPLETED berarti tak ada PENDING,
   PROCESSING, atau FAILED yang masih layak retry. COMPLETED dapat berisi FAILED
   yang sudah mencapai tiga percobaan. Jangan menyamakannya dengan semua sukses.

## API lokal

| Method | Path | Hasil |
| --- | --- | --- |
| GET | `/health` | Kesehatan proses dan jenis penyimpanan. |
| POST | `/batches` | Membuat batch; body contoh pada examples. |
| POST | `/batches/{batchNo}/process` | Menunggu pengiriman selesai; callback bisa datang belakangan. |
| GET | `/batches/{batchNo}` | Progres dan jumlah per status. |
| GET | `/batches/{batchNo}/documents` | Snapshot semua dokumen dan attempt. |
| POST | `/batches/{batchNo}/retry` | Menjadwalkan ulang kegagalan yang masih layak. |
| POST | `/callbacks` | Callback idempotent. |

Response: 201 untuk create; 200 untuk operasi/duplikat callback valid; 400 untuk
input invalid; 404 untuk ID tidak ditemukan; 409 untuk konflik; 502 untuk error
Submit; 504 untuk timeout. Body dibatasi 1 MiB dan 1.000 dokumen per create;
field JSON yang tidak dikenal ditolak. Timeout handler 30 detik. Semua JSON error
memiliki field `error`. Batch tetap tersimpan jika pengiriman menghasilkan 502.

Principal default adalah simulasi: payload `{"fail_first":true}` gagal pada attempt
pertama, `{"reject":true}` selalu gagal, payload object lain diterima. Simulasi
**tidak mengirim callback otomatis**; gunakan endpoint callback atau demo PowerShell.

Untuk mengirim ke API Principal nyata, set `PRINCIPAL_URL` sebelum server dimulai:

```powershell
$env:PRINCIPAL_URL = 'https://principal.example.com/documents'
go run ./cmd/server
```

Alamat itu contoh, bukan layanan tersedia. HTTP client mengirim JSON Document dan
header `Idempotency-Key: request_id`, menolak redirect, serta menerima HTTP 2xx
sebagai accepted. Format body, autentikasi, callback URL, dan semantik retry harus
disesuaikan dengan kontrak Principal sebenarnya. RequestID stabil tidak otomatis
menjamin Principal melakukan deduplikasi.

## Mengapa test tidak flaky

- Barrier/channel menentukan kapan mock Submit sudah aktif dan boleh dilepas.
  Tidak ada `time.Sleep` untuk menebak urutan goroutine.
- Counter aktif dan maksimum memakai atomic; Claim dan callback diuji dengan
  banyak goroutine sekaligus.
- Pengujian cancel menunggu tiga Submit aktif, membatalkan context, lalu menunggu
  ProcessBatch selesai. Counter harus nol, semaphore kosong, 17 dokumen PENDING
  dan tiga FAILED yang masih bisa di-retry. Semua worker terikat WaitGroup.
- Test timeout menunggu `ctx.Done()`. Angka 10 ms hanya memicu deadline; test tidak
  mengasumsikan fungsi selesai pada milidetik tertentu. Timer 5 detik pada helper
  hanya mencegah test menggantung jika ada regresi deadlock.
- HTTP mock memakai httptest lokal, bukan API eksternal. Handler mock membaca body
  sebelum menunggu cancellation agar putusnya koneksi dapat terdeteksi.
- Test utama mencakup semua delapan pembuktian wajib, timeout Submit, validasi,
  snapshot, callback saat Submit berjalan, dan fencing untuk attempt lama.

## PostgreSQL dan trade-off

`db/schema.sql` mengikuti skema awal, menambah request_id stabil, locked_at,
attempt callback, constraint batas attempt, serta unique CallbackID. Kolom
`batches.status` dan `total_documents` dipertahankan untuk menunjukkan kesesuaian
dengan skema awal tetapi **tidak dipakai sebagai sumber status**; view
`batch_progress` menghitungnya langsung. Adapter PostgreSQL membaca view tersebut;
kolom status cache pada batches bukan sumber kebenaran.

Query callback lengkap ada pada bagian 7. Jalankan BEGIN, lock dokumen, CTE
insert+update, periksa duplikat/konflik, lalu COMMIT dalam koneksi yang sama. Jangan
menjalankan query contoh insert bagian 6 sendirian dalam alur produksi. Query
`queries.sql` adalah kumpulan statement berparameter, **bukan file migrasi yang
dapat langsung dijalankan dengan psql -f**.

Adapter memakai `database/sql` dan driver pgx, tanpa ORM, agar batas transaksi dan
`FOR UPDATE SKIP LOCKED` terlihat jelas. Claim satu dokumen berlangsung dalam satu
statement atomik. Semaphore Service tetap membatasi maksimal tiga request Principal
lintas batch; connection pool database bukan pembatas request Principal.

Integration test dengan PostgreSQL server nyata:

```sh
# Gunakan database khusus pengujian; akun perlu izin CREATE SCHEMA.
export TEST_DATABASE_URL='postgres://bulk:change-this-local-password@127.0.0.1:5432/bulk_documents_test?sslmode=disable'
go test -race -count=10 -tags=integration ./...
```

Setiap test membuat schema acak sendiri dan membersihkannya, tanpa DROP DATABASE
atau TRUNCATE tabel pengguna. Tag integration tanpa TEST_DATABASE_URL akan gagal
secara jelas. Suite memeriksa persistence setelah pool dibuka ulang, rollback create
parsial, SKIP LOCKED saat baris dikunci koneksi lain, maksimal 3 Submit lintas batch,
claim dokumen sama, retry 3 kali, backoff, fencing, callback bersamaan, rollback event
jika update gagal, SUCCESS terminal, cancel/timeout, dan operasi campuran.

Pemeriksaan SQL opsional, membutuhkan Node.js dan npm hanya untuk langkah ini:

```sh
cd db/tests
npm ci
npm test
```

Pemeriksaan tersebut menjalankan schema dan seluruh 14 statement bernama pada
PostgreSQL WASM/PGlite, termasuk transaksi, duplikat dan rollback konflik.
PGlite satu sesi tidak membuktikan perilaku lock antarkoneksi; diperlukan
integration test dengan PostgreSQL server untuk itu.

## Kompleksitas

Dengan n dokumen dalam satu batch, p ukuran total payload, dan c record callback:

| Operasi | Waktu CPU in-memory | Ruang tambahan |
| --- | --- | --- |
| CreateBatch | O(n log n + p), ID diurutkan satu kali | O(n + p) |
| ProcessBatch | O(n + p), di luar waktu jaringan | O(n) untuk ID dan error, maksimal 3 worker lokal |
| ProcessDocument | O(ukuran payload), lookup/claim rata-rata O(1) | O(ukuran payload) untuk copy saat claim |
| HandleCallback | O(k) untuk hash/perbandingan k karakter event; akses map rata-rata O(1) | O(k) per event baru |
| RetryFailed / GetBatchStatus | O(n) | O(1), hanya empat counter status |

Total penyimpanan O(n + p + c) untuk seluruh data yang disimpan (n/p dijumlahkan
lintas batch). Waktu jaringan tidak termasuk estimasi CPU dan dapat mendominasi.
Perkiraan waktu pengiriman n dokumen berdurasi seragam t pada instance senggang
adalah sekitar ceil(n/3) x t; tidak termasuk menunggu callback.

### Kompleksitas adapter PostgreSQL

Dengan N seluruh dokumen, n dokumen satu batch, C seluruh event, dan p total payload:

| Operasi | Perkiraan waktu dengan index B-tree | Ruang tambahan aplikasi |
| --- | --- | --- |
| CreateBatch | O(n log N + p), satu transaksi dengan n insert | O(n + p) |
| Batch / PendingIDs / ProcessBatch | O(log N + n + p), di luar jaringan | O(n + p) / O(n) untuk daftar ID |
| Claim / Fail | O(log N + ukuran payload); dapat menunggu contention untuk update | O(ukuran payload) |
| HandleCallback | O(log C + log N), ditambah waktu tunggu lock | O(ukuran event) |
| Retry / Status | O(log N + n); retry juga memelihara index | O(1) di aplikasi |

Ini estimasi algoritmik, bukan jaminan latency planner PostgreSQL. Progres dihitung
langsung dari dokumen sehingga biaya agregasi bertambah sesuai ukuran batch.

## Batas implementasi dan perbaikan berikutnya

- PostgreSQL sudah tersedia dan tahan restart. Mode memori tetap sementara.
  Pagination dan retensi event belum diimplementasikan.
- Belum ada backoff/jitter di service. SQL sudah menyediakan next_retry_at.
- Belum ada job lease/reconciliation otomatis. PROCESSING yang request-nya diterima
  tetapi callback-nya hilang perlu rekonsiliasi dengan Principal; jangan langsung
  mengirim ulang berdasarkan usia lease saja.
- Endpoint ini demo localhost. Sebelum deployment, tambahkan autentikasi callback,
  TLS dari ingress, pembatasan akses create/process, dan redaksi detail error.
- Jaminan pengiriman eksternal realistis adalah at-least-once dengan deduplikasi
  yang disepakati Principal, bukan exactly-once lintas jaringan dan database.

Rujukan: [instalasi Go](https://go.dev/doc/install),
[race detector](https://go.dev/doc/articles/race_detector),
[PostgreSQL SELECT dan locking](https://www.postgresql.org/docs/17/sql-select.html),
[PostgreSQL INSERT ON CONFLICT](https://www.postgresql.org/docs/17/sql-insert.html).
