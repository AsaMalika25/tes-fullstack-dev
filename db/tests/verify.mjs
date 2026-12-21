import { PGlite } from '@electric-sql/pglite';
import fs from 'node:fs';
import { fileURLToPath } from 'node:url';
import assert from 'node:assert/strict';
const root=fileURLToPath(new URL('../../',import.meta.url));
const db=new PGlite();
await db.exec(fs.readFileSync(root+'/db/schema.sql','utf8'));
const source=fs.readFileSync(root+'/db/queries.sql','utf8');
const queries=Object.fromEntries([...source.matchAll(/-- name: (\w+) :\w+\n([\s\S]*?;)/g)].map(m=>[m[1],m[2]]));
async function q(name,args=[]){ assert.ok(queries[name],name);return db.query(queries[name],args); }
await q('PendingIndex');await q('RetryIndex');
const bid=(await db.query("INSERT INTO batches(batch_no) VALUES($1) RETURNING id",['A'])).rows[0].id;
const empty=(await db.query("INSERT INTO batches(batch_no) VALUES($1) RETURNING id",['EMPTY'])).rows[0].id;
for(let i=0;i<20;i++)await db.query('INSERT INTO documents(batch_id,document_no,payload,request_id) VALUES($1,$2,$3,$4)',[bid,'INV-'+i,'{}','request-'+i]);
assert.equal((await q('DocumentsByBatch',['A'])).rows.length,20);
let counts=(await q('BatchCounts')).rows;
assert.equal(counts.find(x=>x.batch_no==='A').pending,20);
assert.equal(counts.find(x=>x.batch_no==='EMPTY').success,0);
assert.equal((await q('UnfinishedBatches')).rows.length,1);
assert.equal((await q('RetryableDocuments',['A'])).rows.length,0);
const claimed=(await q('ClaimPending',['A',3])).rows;assert.equal(claimed.length,3);
assert.ok(claimed.every(d=>d.status==='PROCESSING'&&d.attempt_count===1));
const id=claimed[0].id;
await q('RecordSubmitFailure',[id,1,'network error']);
assert.equal((await q('RetryableDocuments',['A'])).rows.length,1);
assert.equal((await q('RetryFailed',['A'])).rows.length,1);
const again=(await q('ClaimPending',['A',1])).rows;assert.equal(again[0].id,id);assert.equal(again[0].attempt_count,2);
async function callback(id,key,status,attempt){
 await db.exec('BEGIN');
 try{
  const doc=(await q('CallbackLock',[id])).rows[0];assert.ok(doc.attempt_count>0);
  const result=(await q('ApplyCallback',[id,key,status,'{}',attempt,'message'])).rows[0];
  if(result.inserted_callback_id===null){
   const original=(await q('ReadCallback',[key])).rows[0];
   assert.ok(original);assert.equal(original.document_id,id);assert.equal(original.status,status);assert.equal(original.attempt_count,attempt);
  }
  await db.exec('COMMIT');return result;
 }catch(e){await db.exec('ROLLBACK');throw e;}
}
await callback(id,'old-fail','FAILED',1);
assert.equal((await db.query('SELECT status FROM documents WHERE id=$1',[id])).rows[0].status,'PROCESSING');
await callback(id,'old-success','SUCCESS',1);
const duplicate=await callback(id,'old-success','SUCCESS',1);assert.equal(duplicate.inserted_callback_id,null);
await callback(id,'late-fail','FAILED',2);
assert.equal((await db.query('SELECT status FROM documents WHERE id=$1',[id])).rows[0].status,'SUCCESS');
await assert.rejects(callback(claimed[1].id,'old-success','SUCCESS',1));
assert.equal((await db.query('SELECT status FROM documents WHERE id=$1',[claimed[1].id])).rows[0].status,'PROCESSING');
const exampleArgs=[claimed[1].id,'example-event','FAILED','{}',1,'failure'];
assert.equal((await q('InsertCallbackExample',exampleArgs)).rows.length,1);
assert.equal((await q('InsertCallbackExample',exampleArgs)).rows.length,0);
await db.query("UPDATE documents SET status='FAILED',locked_at=NULL,attempt_count=3 WHERE id=$1",[claimed[2].id]);
assert.equal((await q('RetryFailed',['A'])).rows.length,0);
assert.ok((await q('ExpiredProcessing',[new Date(Date.now()+60000).toISOString()])).rows.length>=1);
await assert.rejects(db.query('UPDATE documents SET attempt_count=4 WHERE id=$1',[id]));
await db.query("UPDATE documents SET status='FAILED',locked_at=NULL,next_retry_at=now()+interval '1 hour' WHERE id=$1",[claimed[1].id]);
assert.equal((await q('RetryableDocuments',['A'])).rows.length,0);
assert.equal((await q('UnfinishedBatches')).rows.length,1);
assert.equal((await q('RetryFailed',['A'])).rows.length,0);
console.log(JSON.stringify({engine:'PostgreSQL WASM/PGlite',version:(await db.query('SELECT version()')).rows[0].version,namedStatements:Object.keys(queries).length,checks:'PASS: schema, zero counts, stable list, claim, retry, backoff, callback transaction, duplicates, conflict rollback, stale failure fencing, SUCCESS terminal, attempt cap, expired lease'},null,2));
await db.close();
