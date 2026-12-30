/**
 * Runs before the first paint. A reader who will get the live picture gets its layout at once, with the
 * printed hero standing where the live one will appear. `StoryStage` asks for the prints back with the
 * event when there will be no live picture, and the timer does when even that script never arrives. The
 * prints are shorter, so the reader is put back at the start of their scene, or, past the story, on the same line.
 */
export const PRINTS_EVENT = 'prints';

/** Who can have the live picture: a reader who does not mind motion, in a window with room for it beside or above the words. */
export const LIVE = '(prefers-reduced-motion: no-preference) and ((min-height: 530px) or ((min-width: 640px) and (min-height: 370px)))';

export const WAIT_SCRIPT = `if(window.WebGL2RenderingContext&&matchMedia('${LIVE}').matches){
const story=document.currentScript.parentElement,state=story.dataset;
delete state.still;
addEventListener('scroll',()=>{state.scrolled=''},{once:true,passive:true});
story.addEventListener('${PRINTS_EVENT}',()=>{
const place=scrollY>0?[...document.querySelectorAll('main section, footer')].findLast(part=>part.getBoundingClientRect().top<innerHeight/2):null,top=place?.getBoundingClientRect().top;
delete state.live;state.still='';delete document.documentElement.dataset.paused;
document.querySelector('.closing-machine')?.removeAttribute('data-live');
if(story.contains(place))place.scrollIntoView({behavior:'instant'});
else if(place)scrollBy({top:place.getBoundingClientRect().top-top,behavior:'instant'})},{once:true});
setTimeout(()=>{'live' in state||story.dispatchEvent(new Event('${PRINTS_EVENT}'))},8000)}`;
