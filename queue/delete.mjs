import {createHmac, timingSafeEqual} from 'node:crypto';

function retry(seconds=10) {
  return Object.assign(new Error('Telegram delete deferred'), {retryAfter:seconds});
}

export async function consume(job, env=process.env, send=fetch, now=Math.floor(Date.now()/1000)) {
  const secret=env.TELEGRAM_WEBHOOK_SECRET?.trim();
  const token=env.TELEGRAM_BOT_TOKEN?.trim();
  const match=/^tg-delete:v1:(-?[1-9]\d{0,18}):([1-9]\d{0,9}):(\d{1,12})$/.exec(job?.payload);
  if(!secret || !token || !match || !/^[a-f0-9]{64}$/.test(job.signature) ||
    !timingSafeEqual(createHmac('sha256',secret).update(job.payload).digest(), Buffer.from(job.signature,'hex'))) {
    throw new Error('Invalid delete job');
  }
  const [,chat,id,deadline]=match;
  if(Number(deadline)>now) throw retry(Number(deadline)-now);
  if(now-Number(deadline)>86400) throw new Error('Expired delete job');
  const baseURL=(env.TELEGRAM_API_BASE_URL?.trim() || 'https://api.telegram.org').replace(/\/+$/,'');
  let answer;
  try {
    const res=await send(`${baseURL}/bot${token}/deleteMessage`,{
      method:'POST',redirect:'error',signal:AbortSignal.timeout(9000),
      headers:{'content-type':'application/json'},
      body:JSON.stringify({chat_id:chat,message_id:Number(id)})
    });
    answer=await res.json();
    if(res.ok && answer?.ok && answer.result===true) return;
  } catch { throw retry(); }
  if(answer?.error_code===400 && /message to delete not found/i.test(answer.description)) return;
  if([400,401,403].includes(answer?.error_code)) throw new Error(`Telegram delete rejected: ${answer.error_code}`);
  throw retry(Math.max(10, Number(answer?.parameters?.retry_after)||0));
}
