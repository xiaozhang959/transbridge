import {QueueClient} from '@vercel/queue';
import {consume} from '../queue/delete.mjs';

const queue=new QueueClient({region:'iad1'});
export default queue.handleNodeCallback(async job=>consume(job), {
  retry(error,metadata) {
    const retry=error.retryAfter && metadata.deliveryCount < 5;
    console.warn('delete-reply',metadata.messageId, retry?'retry':'stopped',error.message);
    return retry ? {afterSeconds:Math.min(error.retryAfter,3600)} : {acknowledge:true};
  }
});
