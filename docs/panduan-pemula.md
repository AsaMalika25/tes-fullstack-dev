# Panduan Pemula: Bulk Document Service dengan Go

Proyek ini adalah **backend**: program yang menerima dan mengolah permintaan.
Hasilnya berupa teks JSON di terminal atau API. Anda tidak perlu membuat tampilan
web untuk memenuhi bagian wajib coding test ini.

Mulailah dari langkah 1-5. Setelah demo berjalan, lanjutkan mencoba API dan membaca
kode. Demo terminal memakai memori; server HTTP kini memakai PostgreSQL.
Siapkan koneksi melalui [panduan PostgreSQL](postgresql.md) sebelum menjalankan server.
Untuk mengikuti demo HTTP lama tanpa database, set `$env:STORAGE = 'memory'` di PowerShell.

## 1. Pahami tujuan proyek

Bayangkan Anda mengirim satu map berisi banyak faktur kepada perusahaan lain.
Map itu disebut **batch**, faktur disebut **document**, dan perusahaan penerima
disebut **Principal**.

Principal bisa menerima faktur sekarang, tetapi baru mengabarkan hasilnya nanti.
Pemberitahuan hasil itu disebut **callback**. Karena itu, "request diterima"
berbeda dengan "dokumen selesai diproses".

| Istilah | Arti sederhana |
| --- | --- |
| PENDING | Dokumen belum dikirim. |
| PROCESSING | Dokumen sudah diambil worker; request sedang dikirim atau menunggu hasil. |
| SUCCESS | Principal menyatakan dokumen berhasil; status ini tidak boleh mundur. |
| FAILED | Pengiriman atau pemrosesan gagal. |
| Retry | Mencoba lagi setelah kegagalan; maksimal tiga percobaan total. |
| Goroutine | Pekerjaan Go yang dapat berjalan bersamaan dengan pekerjaan lain. |
| Mutex | Pengunci singkat agar perubahan data tidak bertabrakan. |
| Semaphore | Tiga slot bersama yang membatasi jumlah request aktif. |
| Context | Sinyal pembatalan atau batas waktu suatu pekerjaan. |
| Repository | Bagian kode yang bertanggung jawab menyimpan dan membaca data. |

Contoh: 20 dokumen boleh diproses, tetapi hanya tiga request ke Principal yang
boleh aktif pada saat yang sama. Aturan tiga slot juga berlaku ketika dua batch
diproses bersamaan melalui service yang sama.

## 2. Pasang Go

Untuk Windows:

1. Buka https://go.dev/doc/install dan unduh installer Go untuk Windows.
2. Gunakan rilis stabil yang masih didukung, minimal Go 1.23.
3. Jalankan installer sampai selesai.
4. Tutup terminal lama, lalu buka PowerShell atau terminal VS Code yang baru.
5. Ketik:

```powershell
go version
```

Jika muncul `go version go1.... windows/amd64`, Go sudah terpasang. Angka versi
Anda tidak harus sama dengan versi yang dipakai untuk menguji proyek.

Jika muncul `go is not recognized`, tutup dan buka kembali terminal. Bila masih
gagal, periksa bahwa folder `C:\Program Files\Go\bin` ada di PATH Windows dari
instalasi Go.

VS Code boleh dipakai untuk membaca kode. Extension Go bersifat membantu,
bukan syarat agar perintah dalam panduan ini bekerja.

## 3. Ekstrak dan buka folder proyek

1. Unduh dan ekstrak ZIP proyek.
2. Masuk ke folder **bulk-document-service** yang berisi `go.mod` dan `README.md`.
3. Di VS Code, pilih **File > Open Folder** dan pilih folder tersebut.
4. Pilih **Terminal > New Terminal**.
5. Pastikan terminal berada di folder yang benar:

```powershell
Get-ChildItem go.mod
```

Di Linux/macOS, gunakan `ls go.mod`. Jika file tidak ditemukan, masuk dahulu ke
folder `bulk-document-service` menggunakan `cd`. Semua perintah `go ...` berikut
dijalankan dari folder yang berisi `go.mod` tersebut.

Anda tidak perlu menjalankan `go mod init`; file modul sudah disediakan. Anda juga
tidak perlu mengaktifkan virtual environment Python atau memasang XAMPP/MySQL.

## 4. Jalankan demo otomatis

```powershell
go run ./cmd/demo
```

Go akan mengompilasi kode lalu menjalankannya. Pemanggilan pertama bisa lebih
lama karena Go menyiapkan cache kompilasi.

Demo akan melakukan urutan berikut:

1. Membuat BATCH-DEMO berisi dua dokumen PENDING.
2. Mengirim keduanya. INV-001 diterima; INV-002 sengaja gagal sekali.
3. Mengirim callback SUCCESS untuk INV-001 dua kali. Duplikat tidak menggandakan efek.
4. Mengembalikan INV-002 ke PENDING, lalu mengirimnya pada percobaan kedua.
5. Mengirim callback SUCCESS untuk INV-002.
6. Mengirim FAILED terlambat untuk INV-001; statusnya tetap SUCCESS.

Hasil terakhir akan memuat:

```json
{
  "batch_no": "BATCH-DEMO",
  "status": "COMPLETED",
  "total": 2,
  "counts": {
    "PENDING": 0,
    "PROCESSING": 0,
    "SUCCESS": 2,
    "FAILED": 0
  },
  "done": true
}
```

Pesan kegagalan di tengah demo adalah simulasi yang disengaja. Jika baris akhir
menunjukkan dua SUCCESS, alur demo selesai dengan benar. Urutan key JSON dapat
berbeda dan tidak memengaruhi hasil.

## 5. Periksa kompilasi dan pengujian

Jalankan satu per satu:

```powershell
go build ./...
go vet ./...
go test ./...
```

- `go build`: memeriksa semua paket dapat dikompilasi. Sukses biasanya tanpa teks.
- `go vet`: memeriksa pola kode yang mungkin salah. Sukses biasanya tanpa teks.
- `go test`: menjalankan pengujian; paket dengan test akan menampilkan `ok`.
- `./...`: seluruh paket di dalam folder proyek, termasuk subfolder.

Untuk melihat nama setiap pengujian:

```powershell
go test -v ./...
```

Untuk pengujian concurrency sesuai PDF:

```powershell
go test -race -count=10 ./...
```

`-race` memeriksa akses memori yang bertabrakan, sedangkan `-count=10` menjalankan
test sepuluh kali. Race detector memerlukan CGO dan compiler C yang cocok.

Jika Windows menampilkan `-race requires cgo` atau masalah compiler, program Go
biasa tetap bisa dicoba dengan `go run` dan `go test`. Untuk pemeriksaan race,
gunakan WSL Ubuntu yang sudah tersedia, lalu di terminal Ubuntu jalankan:

```sh
sudo apt update
sudo apt install build-essential
gcc --version
go version
CGO_ENABLED=1 go test -race -count=10 ./...
```

Go perlu dipasang juga di lingkungan WSL, bukan hanya di Windows. Ikuti langkah
Linux pada halaman instalasi resmi Go. Pastikan lokasinya tetap folder proyek.
Panduan ini tidak mengharuskan Anda memasang WSL hanya untuk melihat demo awal.

Lima skenario yang paling mudah dipahami saat membaca test:

| Skenario | Yang diperiksa |
| --- | --- |
| Dua batch berisi total 40 dokumen | Request aktif maksimum tetap tiga. |
| Principal selalu gagal | Setiap dokumen hanya dicoba tiga kali. |
| 100 goroutine meminta dokumen sama | Submit hanya terjadi sekali pada attempt tersebut. |
| Callback sama dikirim 100 kali | Hanya ada satu record callback. |
| Context dibatalkan saat tiga request aktif | Worker selesai; dokumen yang belum dikirim tetap PENDING. |

## 6. Jalankan server API

Setelah demo berhasil, jalankan:

```powershell
go run ./cmd/server
```

Biarkan terminal pertama tetap terbuka. Buka browser di:

```text
http://127.0.0.1:8080/health
```

Responsnya berupa JSON dengan `"status":"ok"` dan `"storage":"postgres"`.
Jika Anda memilih `STORAGE=memory` untuk demo, nilai storage menjadi `memory`.
Alamat `/` tidak menyediakan halaman depan. Endpoint untuk mengecek proses
berjalan adalah `/health`.

Demo terminal sebelumnya dan server ini adalah program terpisah. Batch yang
dibuat oleh `cmd/demo` tidak muncul di server. Jika server ditutup, semua batch
yang ada di memorinya hilang dan perlu dibuat lagi **hanya jika STORAGE=memory**.
Dengan PostgreSQL, data tetap tersimpan setelah restart.

## 7. Coba API dari PowerShell

Buka **terminal kedua**, tetap di folder proyek. Salin satu blok per langkah.
Pastikan server pada terminal pertama masih berjalan dan PRINCIPAL_URL belum
disetel, agar yang digunakan adalah Principal simulasi.

### a. Membuat batch

```powershell
$base = 'http://127.0.0.1:8080'
$body = Get-Content -Raw ./examples/create-batch.json
$batch = Invoke-RestMethod -Method Post -Uri "$base/batches" -ContentType 'application/json' -Body $body
$batch | ConvertTo-Json -Depth 6
```

Server mengembalikan ID dokumen. Simpan ID tersebut di variabel:

```powershell
$documentId = $batch.documents[0].id
$documentId
```

Apabila muncul 409 karena BATCH-001 sudah dibuat, ganti `batch_no` di file contoh
atau restart server demo. Nomor batch yang sama tidak boleh membuat batch ganda.

### b. Mengirim dokumen

```powershell
Invoke-RestMethod -Method Post -Uri "$base/batches/BATCH-001/process" | ConvertTo-Json -Depth 5
```

Dokumen menjadi PROCESSING. Ini normal: pengiriman sudah diterima, tetapi
callback hasil akhir belum datang.

### c. Mengirim callback SUCCESS

```powershell
$callback = @{
    callback_id = 'event-001'
    document_id = $documentId
    status = 'SUCCESS'
    attempt_count = 1
    message = 'Dokumen selesai diproses'
} | ConvertTo-Json

Invoke-RestMethod -Method Post -Uri "$base/callbacks" -ContentType 'application/json' -Body $callback
```

Responsnya `ok: True`. Jalankan perintah `Invoke-RestMethod` yang sama sekali lagi
untuk mencoba duplikat. Hasilnya tetap sukses tanpa mengubah attempt atau
menambahkan record callback kedua.

### d. Memeriksa hasil

```powershell
Invoke-RestMethod -Uri "$base/batches/BATCH-001" | ConvertTo-Json -Depth 5
Invoke-RestMethod -Uri "$base/batches/BATCH-001/documents" | ConvertTo-Json -Depth 6
```

Untuk contoh satu dokumen tersebut, hasil akhirnya COMPLETED dan SUCCESS: 1.

### e. Mencoba retry

Buat batch baru dengan payload `{"fail_first":true}` pada dokumennya, lalu
panggil endpoint process. Pada percobaan pertama, HTTP 502 memang diharapkan;
periksa dokumennya lewat GET, status akan FAILED dengan attempt_count: 1.

Panggil dua endpoint ini secara berurutan, memakai nomor batch yang baru:

```powershell
# Ganti BATCH-RETRY dengan batch_no yang benar-benar Anda buat.
Invoke-RestMethod -Method Post -Uri "$base/batches/BATCH-RETRY/retry"
Invoke-RestMethod -Method Post -Uri "$base/batches/BATCH-RETRY/process"
```

`retry` hanya mengubah FAILED menjadi PENDING. `process` yang mengirimnya lagi.
Kirim callback dengan CallbackID baru dan `attempt_count: 2` untuk menyelesaikannya.
Jika ingin selalu gagal sampai tiga percobaan, gunakan payload `{"reject":true}`.

Demo HTTP otomatis yang mencakup retry tersedia pada `scripts/demo-http.ps1`.
Jalankan dari terminal kedua dengan `./scripts/demo-http.ps1`. Jika kebijakan
PowerShell Anda melarang script, gunakan langkah manual di atas; tidak perlu
mengubah pengaturan keamanan untuk mencoba API.

## 8. Baca kode dalam urutan ini

1. **model.go**: kenali Document, Batch, CallbackRequest, dan interface. Interface
   PrincipalClient berarti service tidak perlu tahu apakah penerima berupa mock
   lokal atau API internet.
2. **cmd/demo/main.go**: lihat pemanggilan fungsi dari create sampai callback.
3. **service.go**: baca ProcessDocument. `s.slots <- struct{}{}` mengambil satu
   slot; `defer` mengembalikan slot saat fungsi selesai.
4. **memory.go**: lihat Claim. Pemeriksaan PENDING dan perubahan PROCESSING berada
   dalam mutex yang sama; worker lain tidak bisa menyelip di antara keduanya.
5. **service_test.go**: baca pengujian retry dan callback terlebih dahulu, lalu
   lanjutkan concurrency test.
6. **httpapi/handler.go**: lihat bagaimana JSON dari HTTP diteruskan ke service.

Alur normalnya: simpan PENDING; ambil slot; claim menjadi PROCESSING dan attempt
bertambah; kirim; lepaskan slot; terima callback; simpan hasil akhir.

Jangan memindahkan pemanggilan Submit ke dalam lock repository. Saat jaringan
lambat, lock tersebut akan ikut menghambat callback dan pembacaan status.

## 9. Pelajari bagian PostgreSQL

SQL dalam proyek menggunakan PostgreSQL, sehingga jangan dimasukkan ke
phpMyAdmin/MySQL. `JSONB`, `FILTER`, dan `SKIP LOCKED` mengikuti PostgreSQL.

Server Go sudah terhubung ke PostgreSQL melalui adapter `database/sql` dan pgx.
Ikuti [panduan koneksi PostgreSQL](postgresql.md) untuk DATABASE_URL, migrasi,
dan pengujian multikoneksi.

Jika PostgreSQL sudah terpasang, buat database khusus latihan melalui pgAdmin
atau psql. Jangan memakai database berisi data penting. Contoh perintah psql:

```sh
createdb -U postgres bulk_documents
psql -U postgres -d bulk_documents -v ON_ERROR_STOP=1 -f db/schema.sql
```

Username `postgres` hanya contoh; sesuaikan dengan akun PostgreSQL Anda.
Jalankan schema sekali pada database kosong. Jika tabel sudah ada, tidak perlu
menjalankannya lagi. File `queries.sql` berisi contoh statement berparameter;
jangan menjalankan seluruh file sekaligus sebagai migrasi.

`$1`, `$2`, dan seterusnya adalah tempat nilai dari aplikasi diikat ke query.
Saat diuji manual melalui psql, gunakan PREPARE dan EXECUTE. Contoh query ringan:

```sql
PREPARE cari_batch(varchar) AS
SELECT id, batch_no FROM batches WHERE batch_no = $1;
EXECUTE cari_batch('BATCH-001');
DEALLOCATE cari_batch;
```

Tidak ada hasil jika batch belum dimasukkan ke PostgreSQL. Batch dari server
in-memory tidak otomatis tersalin ke database tersebut.

Untuk mencoba seluruh query tanpa memasang server PostgreSQL, tersedia test
opsional dengan Node.js dan mesin PostgreSQL WASM:

```sh
cd db/tests
npm ci
npm test
```

Setelah selesai, kembali ke akar proyek dengan `cd ../..`. Test ini memerlukan
internet saat memasang paket dan tidak menguji lock antar banyak koneksi.

## 10. Pahami jawaban desain untuk menjelaskan proyek

**Mengapa tidak cukup membaca PENDING lalu mengubahnya?** Dua worker bisa membaca
dokumen yang sama sebelum salah satunya menulis. Claim atomik memastikan hanya
satu worker yang berhasil mengambil dokumen pada attempt tersebut.

**Mengapa perlu CallbackID?** Principal dapat mengirim ulang pemberitahuan jika
respons kita hilang. ID event memastikan pemberitahuan yang sama tidak dicatat
dua kali. CallbackID berbeda dari ID dokumen.

**Mengapa SUCCESS tidak boleh berubah?** Respons FAILED yang lama dapat terlambat
tiba. Jika dibiarkan menimpa SUCCESS, status akhir akan salah.

**Apakah COMPLETED selalu berarti semua berhasil?** Tidak. Batch juga selesai jika
semua dokumen sudah final, termasuk dokumen FAILED yang tiga percobaannya habis.
Periksa counter SUCCESS dan FAILED untuk mengetahui hasilnya.

**Mengapa tidak menjanjikan exactly-once?** Database kita dan API Principal tidak
berbagi satu transaksi. Saat jaringan putus, Principal mungkin sudah menerima
dokumen meskipun kita melihat error. RequestID stabil dan rekonsiliasi diperlukan
agar retry aman.

Penjelasan teknis yang lebih lengkap ada di `docs/answers.md`, sedangkan hasil
pemeriksaan ada di `docs/validasi.md`.

## Kendala yang sering muncul

| Pesan/keadaan | Langkah yang dilakukan |
| --- | --- |
| `go.mod file not found` | Pindah ke folder yang berisi go.mod. |
| `address already in use` | Hentikan server lama dengan Ctrl+C sebelum menjalankan server baru. |
| `connection refused` | Jalankan server di terminal pertama dan periksa port 8080. |
| HTTP 409 saat create | Gunakan batch_no baru; nomor batch harus unik. |
| HTTP 502 dengan fail_first | Kegagalan simulasi; lanjutkan retry lalu process. |
| HTTP 502 dengan reject | Setiap attempt akan gagal; setelah tiga percobaan retry tidak menambah pekerjaan. |
| Status masih PROCESSING | Kirim callback; diterima Principal belum berarti selesai. |
| Batch hilang setelah restart | Periksa STORAGE; mode memory bersifat sementara. PostgreSQL memakai data persisten. |
| Query PostgreSQL gagal di MySQL | Jalankan di PostgreSQL, bukan phpMyAdmin. |

Rujukan resmi: https://go.dev/doc/install dan
https://go.dev/doc/articles/race_detector.
