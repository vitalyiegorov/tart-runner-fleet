/**
 * Runs as soon as the scenes are on the page, before any other script. The scene that has last come past the middle of
 * the window has the word; `story.css` fades the others out and this one in, with its print. Only the change follows the
 * scroll, never the fading: that ends by itself wherever the reader stops, and there is nothing Safari could leave half
 * done. It waits a moment for the next print, which is why the one after it is already on its way.
 * Once the picture is live, it decides instead; see `stage/words.ts`. A page of prints shows the words of all scenes.
 */
export const WORDS_SCRIPT = `if(!('still' in document.currentScript.parentElement.dataset)){
const story=document.currentScript.parentElement,scenes=[...story.querySelectorAll('.scene')],past=new Set(scenes.slice(0,1)),prints={};
let due;
const load=scene=>{
const print=[...scene?.querySelectorAll('.still>span')??[]].find(span=>getComputedStyle(span).display!=='none');
const url=print?.style.backgroundImage.slice(5,-2);
if(!url)return;
if(!prints[url]){prints[url]=new Image();prints[url].src=url}
return prints[url].decode().catch(()=>{})};
const watch=new IntersectionObserver(async moves=>{
for(const {isIntersecting,target} of moves)past[isIntersecting?'add':'delete'](target);
const now=scenes.findLast(scene=>past.has(scene))??scenes[0];
if('live' in story.dataset){watch.disconnect();return}
if(now===due)return;
due=now;
await Promise.race([load(now),new Promise(go=>setTimeout(go,400))]);
if('live' in story.dataset||now!==due)return;
for(const scene of scenes)scene.toggleAttribute('data-now',scene===now);
load(scenes[scenes.indexOf(now)+1])},{rootMargin:'99999px 0px -50%'});
for(const scene of scenes)watch.observe(scene)}`;
