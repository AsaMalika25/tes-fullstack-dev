# Contoh pengujian manual untuk reviewer

Gunakan dua file pembuatan batch yang terpisah agar data normal tidak perlu diubah
menjadi data gagal ketika mencoba retry.

| File | Tujuan | Hasil yang diharapkan |
| --- | --- | --- |
| `create-batch.json` | Membuat satu dokumen normal pada BATCH-001 | PROCESSING setelah process; SUCCESS setelah callback |
| `create-batch-retry.json` | Membuat satu dokumen dengan `reject: true` pada TEST-RETRY-001 | FAILED pada setiap pengiriman; maksimal tiga attempt |
| `callback.json` | Contoh event hasil untuk dokumen normal | Event tercatat sekali, status dokumen menjadi SUCCESS |

## Persiapan

Perintah berikut untuk **Windows CMD** dan dijalankan dari folder yang berisi
`go.mod`. PostgreSQL, database, dan schema harus sudah siap sesuai
[panduan PostgreSQL](../docs/postgresql.md). Jalankan migrasi hanya sekali pada
database kosong.

Pada terminal pertama, gunakan Principal simulasi bawaan:

```cmd
set "DATABASE_URL=postgres://postgres:PASSWORD_ANDA@127.0.0.1:5432/bulk_documents?sslmode=disable"
set "STORAGE=postgres"
set "PRINCIPAL_URL="
go run ./cmd/server
```

Ganti PASSWORD_ANDA dengan password PostgreSQL lokal; jangan masukkan kredensial
nyata ke repo. Kosongnya PRINCIPAL_URL memilih simulasi: flag reject pada contoh
hanya ditafsirkan oleh simulasi, bukan kontrak untuk Principal eksternal.

Biarkan server berjalan. Buka CMD kedua pada folder proyek:

```cmd
curl.exe "http://127.0.0.1:8080/health"
```

Hasil yang diharapkan: status ok, storage postgres.

## 1. Alur normal sampai SUCCESS

Buat dan proses batch:

```cmd
curl.exe -X POST "http://127.0.0.1:8080/batches" -H "Content-Type: application/json" --data-binary "@examples/create-batch.json"
curl.exe -X POST "http://127.0.0.1:8080/batches/BATCH-001/process"
```

Create menghasilkan HTTP 201 dengan dokumen PENDING dan attempt_count 0.
Process menghasilkan HTTP 200; dokumen menjadi PROCESSING, attempt_count 1.
Diterima Principal belum berarti SUCCESS.

Catat ID dokumen dari response create atau endpoint berikut:

```cmd
curl.exe "http://127.0.0.1:8080/batches/BATCH-001/documents"
```

Edit `examples/callback.json`: isi document_id dengan **ID dari response** dan
attempt_count dengan 1. PostgreSQL menghasilkan string ID angka; jangan menebak
ID berdasarkan urutan contoh. Untuk pengujian baru, gunakan callback_id unik.
Callback SUCCESS dikirim manual karena simulasi tidak mengirim callback otomatis.

Kirim file callback yang sudah diisi dua kali:

```cmd
curl.exe -X POST "http://127.0.0.1:8080/callbacks" -H "Content-Type: application/json" --data-binary "@examples/callback.json"
curl.exe -X POST "http://127.0.0.1:8080/callbacks" -H "Content-Type: application/json" --data-binary "@examples/callback.json"
curl.exe "http://127.0.0.1:8080/batches/BATCH-001"
```

Keduanya menghasilkan HTTP 200, tetapi hanya satu event identik yang tercatat.
Hasil akhir batch: COMPLETED, SUCCESS 1, done true. Memanggil process lagi tidak
mengirim ulang dokumen SUCCESS.

## 2. Selalu gagal sampai batas tiga attempt

Buat batch pengujian retry tanpa mengubah contoh normal:

```cmd
curl.exe -X POST "http://127.0.0.1:8080/batches" -H "Content-Type: application/json" --data-binary "@examples/create-batch-retry.json"
```

Percobaan pertama:

```cmd
curl.exe -X POST "http://127.0.0.1:8080/batches/TEST-RETRY-001/process"
```

Hasil: HTTP 502 karena penolakan simulasi yang disengaja; dokumen FAILED,
attempt_count 1. Batch tetap tersimpan.

Percobaan kedua:

```cmd
curl.exe -X POST "http://127.0.0.1:8080/batches/TEST-RETRY-001/retry"
curl.exe -X POST "http://127.0.0.1:8080/batches/TEST-RETRY-001/process"
```

Retry menghasilkan retried 1. Process kembali menghasilkan HTTP 502 dan
attempt_count menjadi 2.

Percobaan ketiga:

```cmd
curl.exe -X POST "http://127.0.0.1:8080/batches/TEST-RETRY-001/retry"
curl.exe -X POST "http://127.0.0.1:8080/batches/TEST-RETRY-001/process"
```

Dokumen tetap FAILED, attempt_count menjadi 3. Uji bahwa percobaan keempat diblokir:

```cmd
curl.exe -X POST "http://127.0.0.1:8080/batches/TEST-RETRY-001/retry"
curl.exe -X POST "http://127.0.0.1:8080/batches/TEST-RETRY-001/process"
curl.exe "http://127.0.0.1:8080/batches/TEST-RETRY-001/documents"
curl.exe "http://127.0.0.1:8080/batches/TEST-RETRY-001"
```

Retry menghasilkan retried 0. Process menghasilkan HTTP 200 karena tidak ada
dokumen PENDING yang dapat dikirim; **tidak terjadi Submit keempat**.
Dokumennya tetap ID yang sama, FAILED, attempt_count 3. Batch menjadi COMPLETED
dengan FAILED 1 dan done true karena seluruh kesempatan retry sudah habis.
COMPLETED tidak selalu berarti seluruh dokumen SUCCESS.

## Mengulang demonstrasi dan memeriksa data

Tidak perlu menghapus batch sebelumnya. Jika batch_no sudah ada, create menghasilkan
HTTP 409. Gunakan batch_no baru pada file JSON dan samakan nama pada URL process,
retry, status, serta documents. Mengedit JSON tidak mengubah data yang sudah tersimpan.

Di Navicat, Refresh tabel documents dan document_callbacks. Jumlah attempt bukan
ID dokumen. Retry hanya mengubah FAILED menjadi PENDING; process berikutnya yang
menaikkan attempt_count. Tidak perlu mengisi atau mengubah status/attempt secara
manual di database.

## Bukti otomatis untuk submission

File JSON membantu reviewer mencoba API. Batas concurrency, claim ganda,
idempotency paralel, cancellation, dan aturan lain dibuktikan oleh unit test:

```cmd
go build ./...
go test -race -count=10 ./...
```

Integration test PostgreSQL membutuhkan TEST_DATABASE_URL sesuai
[panduan PostgreSQL](../docs/postgresql.md):

```cmd
go test -race -count=10 -tags=integration ./...
```
