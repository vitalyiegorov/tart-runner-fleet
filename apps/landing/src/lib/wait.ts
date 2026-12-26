/**
 * Runs before the first paint. A reader who will get the live picture gets its layout at once, with the
 * printed hero standing where the live one will appear. `StoryStage` asks for the prints back with the
 * event when there will be no live picture, and the timer does when even that script never arrives. The
 * prints are shorter, so the reader is put back in their place.
 */
export const PRINTS_EVENT = 'prints';

export const WAIT_SCRIPT = `if(window.WebGL2RenderingContext&&!matchMedia('(prefers-reduced-motion: reduce)').matches){
const story=document.currentScript.parentElement,state=story.dataset;
delete state.still;
story.addEventListener('${PRINTS_EVENT}',()=>{
const place=scrollY>0?[...document.querySelectorAll('main section, footer')].findLast(part=>part.getBoundingClientRect().top<innerHeight/2):null;
delete state.live;state.still='';delete document.documentElement.dataset.paused;
document.querySelector('.closing-machine')?.removeAttribute('data-live');
place?.scrollIntoView({behavior:'instant'})},{once:true});
setTimeout(()=>{'live' in state||story.dispatchEvent(new Event('${PRINTS_EVENT}'))},8000)}`;
