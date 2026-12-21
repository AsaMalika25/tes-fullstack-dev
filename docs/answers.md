# Jawaban transaksi dan performance

## A. Risiko SELECT lalu UPDATE tanpa locking

Contoh dokumen 42 berstatus PENDING. Worker A menjalankan SELECT dan melihat
PENDING. Sebelum A mengubah data, worker B membaca nilai yang sama. Keduanya
kemudian melakukan UPDATE PROCESSING dan mengirim dokumen 42 ke Principal.
Walaupun akhirnya hanya ada satu baris PROCESSING, efek jaringan sudah dua kali.
Transaksi biasa pada READ COMMITTED tidak otomatis mencegah pola tersebut.

Dua mitigasi yang dapat dipilih:

1. **Pessimistic locking.** Dalam satu transaksi, ambil baris dengan
   `SELECT ... FOR UPDATE SKIP LOCKED`, ubah status dan attempt, lalu COMMIT.
   Worker lain melewati baris yang dikunci. Panggilan jaringan dilakukan sesudah
   commit agar transaksi tidak menahan lock selama menunggu Principal.
2. **Conditional update/CAS.** Jalankan
   `UPDATE documents SET status='PROCESSING', attempt_count=attempt_count+1
   WHERE id=$1 AND status='PENDING' AND attempt_count<max_attempts RETURNING *`.
   Hanya worker yang mendapat satu baris hasil yang boleh mengirim. Nol baris
   berarti claim kalah atau dokumen tidak layak diproses.

Repository in-memory menggunakan mutex untuk operasi yang setara CAS. Semaphore
menyelesaikan masalah berbeda: membatasi request jaringan, bukan kepemilikan
baris. Semaphore tiga slot saja masih memungkinkan tiga worker mengirim ID sama
jika claim tidak atomik.

## B. Transaction, row-level lock, dan unique constraint

| Mekanisme | Contoh masalah yang diselesaikan | Yang tidak diselesaikan sendiri |
| --- | --- | --- |
| Transaction | Insert callback berhasil tetapi update dokumen gagal: rollback keduanya. | Dua transaksi bisa sama-sama membaca PENDING tanpa locking/CAS. |
| Row-level lock | Dua CallbackID berbeda tiba untuk dokumen sama; perubahan dokumen diserialkan. | CallbackID sama untuk dokumen berbeda masih memerlukan constraint unik global. |
| Unique constraint | Dua goroutine menyimpan callback event-42 bersamaan; hanya satu insert lolos. | Tidak otomatis mengubah status dokumen secara atomik atau melindungi SUCCESS. |

Alur callback pada desain PostgreSQL: BEGIN, lock baris dokumen, validasi dokumen
sudah pernah di-claim, insert callback dengan ON CONFLICT DO NOTHING, update
bersyarat hanya jika insert baru, lalu COMMIT. Bila insert tidak menghasilkan
baris, baca event lama. Isi identik berarti duplikat yang aman; isi berbeda adalah
konflik dan transaksi dibatalkan. Jika validasi/SQL gagal, lakukan ROLLBACK.

Update FAILED hanya boleh mengenai PROCESSING dengan nomor attempt sesuai;
update apapun tidak boleh menimpa SUCCESS. SUCCESS dari attempt lama boleh
menyelesaikan dokumen. Dalam memori, semua langkah tersebut berada di dalam satu
critical section. Penghitungan progres membaca snapshot, bukan menaikkan counter
pada setiap callback, sehingga duplikat tidak menggandakan counter sukses.

Constraint `UNIQUE(callback_id)` berasumsi satu namespace event Principal.
Jika ada beberapa Principal atau tenant, ubah menjadi kunci gabungan yang
menyertakan namespace. Kesepakatan itu harus ditetapkan sebelum integrasi.

## C. Recovery setelah Principal menerima, tetapi update lokal gagal

Contoh: dokumen 42 di-claim pada attempt 1, COMMIT berhasil, Principal menerima
request. Koneksi database kemudian putus ketika kita mencoba menyimpan hasil
lokal. Kita tidak boleh menyimpulkan Principal belum menerima hanya karena
penyimpanan kita gagal.

Desain ini menyimpan PROCESSING **sebelum** jaringan dipanggil, jadi penerimaan
request tidak memerlukan update sukses tambahan. Namun masalah ketidakpastian
tetap ada: Principal sudah menerima, respons HTTP hilang, service melihat error,
atau commit callback gagal. Dokumen dapat terlihat FAILED atau terus PROCESSING.

Penanganan yang diperlukan pada implementasi persisten:

1. Simpan `request_id` stabil sebelum pengiriman dan kirim sebagai idempotency key.
   Semua retry merujuk dokumen logis yang sama. Principal harus mendukung serta
   menyepakati semantik deduplikasi itu; header saja tidak menciptakan jaminan.
2. Callback autentik yang terlambat masih boleh membawa FAILED/PENDING setelah
   retry menjadi SUCCESS. Insert callback dan status dilakukan dalam satu transaksi.
   Principal perlu mengirim ulang callback bila respons penerimaan callback hilang.
3. Job rekonsiliasi membaca PROCESSING dengan `locked_at` melewati cutoff lease.
   Tanyakan status kepada Principal menggunakan request_id. Jika sudah selesai,
   simpan hasilnya; jika masih aktif, perpanjang pengamatan; jika dipastikan tidak
   pernah diterima atau gagal, jadwalkan retry sesuai batas dan backoff.
4. Jangan langsung mengubah seluruh lease kedaluwarsa ke PENDING. Itu dapat
   mengirim ulang request yang masih berjalan. Gunakan pemeriksaan status,
   idempotency Principal, serta attempt/version sebagai fencing token saat
   mengambil alih. Fencing database sendiri tidak dapat menghentikan request
   jaringan lama yang sudah sampai ke Principal.
5. Bila status tidak dapat diketahui, pertahankan status rekonsiliasi/alert sesuai
   kebijakan bisnis. Jangan mengklaim dokumen gagal pasti atau sukses pasti.

Outbox relevan jika pembuatan batch harus menjamin pekerjaan pengiriman tidak
hilang saat proses mati: tulis dokumen dan event outbox dalam transaksi yang sama,
lalu dispatcher membaca outbox. Dispatcher tetap bisa mati sesudah mengirim
sebelum menandai event selesai, jadi penerima masih perlu idempotensi.

Jaminan realistis adalah at-least-once delivery dengan deduplikasi di penerima,
bukan exactly-once lintas database lokal dan Principal. Batas tiga attempt juga
berarti retry tidak menjamin eventual success. Pada versi proyek ini, cancellation
membersihkan claim aktif ke FAILED yang masih retryable; job rekonsiliasi otomatis,
penyimpanan tahan restart, dan outbox belum diimplementasikan.

## D. Menganalisis query lambat

Misalnya pengambilan PENDING untuk batch besar mulai lambat. Pertama periksa
query SELECT pada database latihan/staging dengan data representatif:

```sql
PREPARE inspect_pending(bigint, integer) AS
SELECT id FROM documents
WHERE batch_id=$1 AND status='PENDING'
ORDER BY id LIMIT $2;

EXPLAIN (ANALYZE, BUFFERS) EXECUTE inspect_pending(42, 3);
DEALLOCATE inspect_pending;
```

Angka 42 dan 3 adalah contoh parameter saat investigasi, bukan nilai yang
di-hardcode ke query aplikasi. Bacalah hasil sebagai berikut:

- **Seq Scan vs Index Scan:** Seq Scan atas jutaan baris untuk mengambil tiga
  dokumen satu batch berpotensi mahal. Namun Seq Scan pada tabel kecil atau query
  yang mengambil hampir seluruh tabel dapat menjadi pilihan yang benar.
- **Estimated rows vs actual rows:** estimasi 10 tetapi aktual 500.000 berarti
  planner salah memperkirakan selektivitas; keputusan join/index dapat memburuk.
  Periksa distribusi data dan jalankan ANALYZE setelah perubahan data besar.
- **Loops:** node dengan actual time kecil tetapi loops 100.000 dapat menjadi
  sumber biaya besar. Actual rows/time pada node dilaporkan per loop; evaluasi
  perkaliannya sebelum menyimpulkan node tersebut murah.
- **Buffers:** shared hit menunjukkan blok ditemukan di cache; shared read
  menunjukkan blok dibaca melalui buffer manager. Read yang besar perlu
  dikaitkan dengan I/O, cache, dan ukuran data; jangan menyamakannya otomatis
  dengan pembacaan disk fisik karena cache sistem operasi dapat terlibat.
- **Rows Removed by Filter:** banyak baris dibaca lalu dibuang dapat menunjukkan
  filter tidak didukung index yang sesuai.
- **Sort Method external merge / Disk / temp read-written:** sort melampaui memori.
  Coba index yang mendukung urutan/filter, kurangi baris lebih awal, atau evaluasi
  work_mem per sesi berdasarkan concurrency; jangan menaikkan global tanpa hitung.

Langkah perbaikan: perbarui statistik, ukur index `(batch_id,status,id)`, bandingkan
partial index PENDING jika subset kecil, dan pastikan predikat query cocok dengan
predikat index. Periksa juga bentuk query dan kebutuhan kolom; hindari membaca
payload JSON besar bila hanya memerlukan ID untuk antrean worker. Ulangi pengukuran
dengan parameter yang mewakili batch kecil dan besar. Bandingkan waktu, buffer,
ukuran index, dan biaya write, bukan sekadar memastikan tulisan Index Scan muncul.

**EXPLAIN ANALYZE benar-benar menjalankan statement.** Pada UPDATE/DELETE di
production, itu dapat mengubah data, menahan lock, memicu trigger, dan menambah
WAL/beban. Utamakan EXPLAIN tanpa ANALYZE atau pengujian di staging. BEGIN lalu
ROLLBACK dapat mengembalikan perubahan baris biasa pada uji terkendali, tetapi
tidak membatalkan semua efek samping, seperti sequence dan efek eksternal trigger.

Rujukan resmi:

- https://www.postgresql.org/docs/17/sql-select.html
- https://www.postgresql.org/docs/17/sql-insert.html
- https://www.postgresql.org/docs/17/explicit-locking.html
- https://www.postgresql.org/docs/17/using-explain.html

## Implementasi adapter PostgreSQL

`internal/docproc/postgres.go` kini menjalankan desain transaksi di atas melalui
`database/sql` dan driver pgx. `Create` memakai satu transaksi untuk batch dan semua
dokumen. `Claim` mengunci maksimal satu ID menggunakan SKIP LOCKED setelah Service
mendapat slot, memperbarui attempt dan status, lalu melepas lock sebelum Submit.
`ApplyCallback` memakai READ COMMITTED, unique callback_id, dan lock dokumen. Query
baru setelah ON CONFLICT tanpa row dapat melihat event pemenang transaksi lain dan
membandingkan isinya. Insert event dan update status commit bersama. `Batch` memakai
snapshot REPEATABLE READ; `Status` satu query pada view batch_progress. Kolom cache
status pada tabel batches tidak dipakai sebagai sumber kebenaran.

Enam integration test multikoneksi memeriksa SQL nyata, termasuk rollback ketika
update callback ditolak constraint, contention baris, retry, cancellation, dan
persistence. Panduan menjalankan serta batas adapter ada di [postgresql.md](postgresql.md).
