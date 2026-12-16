import {test} from 'node:test';
import assert from 'node:assert/strict';
import {createHmac} from 'node:crypto';
import {consume} from '../queue/delete.mjs';
const env={TELEGRAM_WEBHOOK_SECRET:'test-secret',TELEGRAM_BOT_TOKEN:'fixture'};
function job(when=100){const payload=`tg-delete:v1:-101:55:${when}`;return {payload,signature:createHmac('sha256',env.TELEGRAM_WEBHOOK_SECRET).update(payload).digest('hex')}}
test('only deletes signed, due bot reply and accepts replay after deletion',async()=>{
 let calls=0;
 async function send(url,options){calls++;assert.equal(url,'https://api.telegram.org/botfixture/deleteMessage');assert.deepEqual(JSON.parse(options.body),{chat_id:'-101',message_id:55});return Response.json(calls===1?{ok:true,result:true}:{ok:false,error_code:400,description:'Bad Request: message to delete not found'},{status:calls===1?200:400})}
 await assert.rejects(consume({...job(),payload:'tg-delete:v1:-101:56:100'},env,send,100));
 await assert.rejects(consume(job(105),env,send,100));assert.equal(calls,0);
 await consume(job(),env,send,100);await consume(job(),env,send,110);assert.equal(calls,2);
});
test('transient failures are retriable, no token in errors',async()=>{
 for(const send of [async()=>Response.json({ok:false,error_code:429,parameters:{retry_after:25}},{status:429}),async()=>{throw new Error('fixture')}])await assert.rejects(consume(job(),env,send,100),err=>!err.message.includes('fixture')&&err.retryAfter>=10)
});
