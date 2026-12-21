# Menghubungkan Go ke PostgreSQL

Server HTTP sekarang menyimpan batch, dokumen, attempt, dan callback di PostgreSQL.
Keenam fungsi Service dan endpoint tetap digunakan. `cmd/demo` hanya demo memori.

## 1. Siapkan database

Pilih satu cara berikut.

### PostgreSQL lokal atau pgAdmin (Windows)

Pasang PostgreSQL beserta pgAdmin, lalu buka pgAdmin. Gunakan username/password
PostgreSQL yang dibuat saat instalasi. Buat database `bulk_documents` melalui menu
**Databases → Create → Database**. Database harus kosong saat bootstrap schema.

Database lokal biasanya berjalan pada host `localhost`, port `5432`, user `postgres`.
Sesuaikan jika instalasi Anda menggunakan nilai lain. Ini PostgreSQL, bukan MySQL;
file SQL proyek tidak dijalankan melalui phpMyAdmin.

### Docker Desktop

Jalankan dari folder repo:

```powershell
Copy-Item .env.example .env
# Edit .env: ganti POSTGRES_PASSWORD dan password dalam DATABASE_URL.
docker compose up -d --wait postgres
```

Compose membuat user `bulk` dan database `bulk_documents`. Data disimpan di named
volume `postgres_data`, sehingga `docker compose stop`/`start` mempertahankan data.
Perubahan POSTGRES_PASSWORD hanya diterapkan pada inisialisasi volume pertama;
untuk volume yang sudah berisi data, ubah password user melalui PostgreSQL.

## 2. Isi koneksi dari PowerShell

Contoh untuk instalasi PostgreSQL lokal dengan akun `postgres`:

```powershell
$env:DATABASE_URL = 'postgres://postgres:PASSWORD_ANDA@localhost:5432/bulk_documents?sslmode=disable'
```

Contoh untuk Docker, samakan password dengan `.env`:

```powershell
$env:DATABASE_URL = 'postgres://bulk:change-this-local-password@127.0.0.1:5432/bulk_documents?sslmode=disable'
```

Gunakan URL encoding jika password mengandung karakter khusus, misalnya `@` menjadi
`%40`, `#` menjadi `%23`, dan `%` menjadi `%25`. Jangan commit `.env` atau URL koneksi
asli. Go membaca environment shell; Go tidak otomatis memuat `.env`. `.env` hanya
dibaca otomatis oleh Docker Compose. `sslmode=disable` pada contoh adalah untuk
PostgreSQL lokal; gunakan konfigurasi TLS sesuai server untuk koneksi remote.

Pada Bash/Linux:

```sh
export DATABASE_URL='postgres://bulk:change-this-local-password@127.0.0.1:5432/bulk_documents?sslmode=disable'
```

## 3. Buat tabel dan jalankan server

```powershell
go mod download
go run ./cmd/migrate
go run ./cmd/server
```

Jalankan `cmd/migrate` **sekali pada database kosong**. Perintah ini menjalankan
`db/schema.sql` dalam transaksi. Jika tabel sudah ada, bootstrap menolak menimpa
data; ini bukan migrasi upgrade. Jika Anda sudah menerapkan schema lama, periksa
view `batch_progress`: file lama memiliki koma yang salah pada agregasi `failed`.
Buat ulang view menggunakan definisi yang sudah diperbaiki dalam `db/schema.sql`
setelah meninjau schema yang ada; jangan menghapus tabel berisi data.

Buka terminal kedua:

```powershell
Invoke-RestMethod 'http://127.0.0.1:8080/health'
```

Hasil: `status = ok`, `storage = postgres`. Database yang tidak dapat dihubungi
membuat startup gagal; server tidak berpindah otomatis ke penyimpanan lain.

## 4. Coba alur lengkap

Dengan Principal simulasi bawaan, payload `{}` diterima tetapi callback harus
Anda kirim sendiri. Jalankan di terminal kedua:

```powershell
$body = @{
    batch_no = 'PG-DEMO-001'
    documents = @(@{ document_no = 'INV-001'; payload = @{ amount = 100000 } })
} | ConvertTo-Json -Depth 5

$batch = Invoke-RestMethod -Method Post 'http://127.0.0.1:8080/batches' -ContentType 'application/json' -Body $body
$id = $batch.documents[0].id

Invoke-RestMethod -Method Post 'http://127.0.0.1:8080/batches/PG-DEMO-001/process'

$callback = @{
    callback_id = "pg-demo-success-$id"
    document_id = $id
    status = 'SUCCESS'
    attempt_count = 1
} | ConvertTo-Json

Invoke-RestMethod -Method Post 'http://127.0.0.1:8080/callbacks' -ContentType 'application/json' -Body $callback
# Duplikat identik tidak membuat event baru.
Invoke-RestMethod -Method Post 'http://127.0.0.1:8080/callbacks' -ContentType 'application/json' -Body $callback
Invoke-RestMethod 'http://127.0.0.1:8080/batches/PG-DEMO-001'
```

Hasil akhir: `COMPLETED`, `SUCCESS = 1`, `done = true`. Untuk mencoba lagi, gunakan
batch_no baru; batch_no yang sama menghasilkan HTTP 409.

Hentikan server dengan Ctrl+C lalu jalankan lagi dengan DATABASE_URL yang sama.
Status batch tetap ada. Melalui Query Tool pgAdmin, Anda juga dapat memeriksa:

```sql
SELECT * FROM batch_progress ORDER BY id;
SELECT id, batch_id, document_no, status, attempt_count, request_id FROM documents ORDER BY id;
SELECT callback_id, document_id, status FROM document_callbacks ORDER BY id;
```

ID dokumen PostgreSQL berupa string angka pada JSON, misalnya `"1"`. Gunakan ID
response, bukan contoh `doc-...` milik repository memori. Saat memanggil fungsi
CreateBatch langsung dari Go, biarkan Document.ID kosong untuk adapter PostgreSQL.
RequestID dibuat acak dan tetap sama sepanjang retry.

## 5. Verifikasi

Unit test tanpa database:

```powershell
go build ./...
go vet ./...
go test -race -count=10 ./...
```

Untuk integration test, buat database **terpisah** `bulk_documents_test` di pgAdmin.
Akun pengujian harus dapat membuat schema di database itu. Untuk Docker, gunakan:

```powershell
docker compose exec postgres createdb -U bulk bulk_documents_test
$env:TEST_DATABASE_URL = 'postgres://bulk:change-this-local-password@127.0.0.1:5432/bulk_documents_test?sslmode=disable'
go test -race -count=10 -tags=integration ./...
```

Untuk PostgreSQL lokal, sesuaikan user/password/host pada TEST_DATABASE_URL.
Setiap test membuat schema acak, memakai koneksi pool sendiri, lalu menghapus
schema miliknya. Pengujian tidak menghapus database atau tabel pengguna.
`-tags=integration` tanpa TEST_DATABASE_URL sengaja gagal sehingga hasil tidak
terlihat lulus akibat pengujian yang dilewati. Race detector memerlukan compiler C;
pada Windows dapat dijalankan melalui WSL dengan Go, GCC, dan PostgreSQL yang dapat
diakses dari WSL. Sesuaikan host database sesuai jaringan WSL Anda.

Skenario utama: beberapa batch berbagi tiga slot, banyak worker meng-claim ID sama,
baris terkunci dilewati SKIP LOCKED, retry maksimal tiga attempt, callback identik
bersamaan, late FAILED setelah SUCCESS, rollback atomik, cancellation/timeout, dan
operasi campuran. Barrier/channel menentukan urutan; timer hanya pembatas deadlock.

## Desain dan batas

- `database/sql` mengelola pool maksimal 10 koneksi, 5 idle, umur koneksi 30 menit.
  Pool dipakai seluruh request dan ditutup saat shutdown; bukan dibuat per handler.
- Claim mengunci satu dokumen dengan `FOR UPDATE SKIP LOCKED`, menaikkan attempt,
  dan mengubah status dalam satu statement. Lock selesai sebelum Submit.
- Callback memakai transaksi READ COMMITTED, lock baris dokumen, unique CallbackID,
  insert `ON CONFLICT DO NOTHING RETURNING id`, lalu update bersyarat. Efek insert
  dan update di-commit bersama; error membatalkan keduanya. CallbackID identik dengan
  isi berbeda menghasilkan konflik. SUCCESS bersifat terminal.
- Retry hanya untuk FAILED dengan attempt < max_attempts dan next_retry_at sudah
  jatuh tempo. Scheduling exponential backoff belum diimplementasikan, tetapi nilai
  next_retry_at yang disetel sistem lain dihormati adapter.
- Status dibaca dari view agregasi, sehingga callback duplikat tidak menggandakan
  counter dan cache status batch tidak menjadi sumber kebenaran.
- Tidak ada job recovery otomatis. Jika database putus saat cleanup, locked_at dan
  request_id membantu rekonsiliasi. Periksa Principal sebelum mengirim ulang;
  timeout koneksi tidak membuktikan request eksternal gagal. Pembahasan jaminan
  at-least-once dan outbox ada di [answers.md](answers.md).
- Keenam fungsi tetap menerima context; cleanup setelah cancel memakai context
  terpisah dengan timeout dua detik. Maksimal tiga Submit berlaku per satu Service
  yang dipakai bersama dalam satu instance, sesuai tugas.
