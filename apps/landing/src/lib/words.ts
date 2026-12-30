/**
 * Runs as soon as the scenes are on the page, before any other script. The scene that has last come past the middle of
 * the window has the word; `story.css` fades the others out and this one in. Only the change follows the scroll, never
 * the fading: that ends by itself wherever the reader stops, and there is nothing Safari could leave half done.
 * Once the picture is live, it decides instead; see `stage/words.ts`.
 */
export const WORDS_SCRIPT = `{
const story=document.currentScript.parentElement,scenes=[...story.querySelectorAll('.scene')],past=new Set(scenes.slice(0,1));
const watch=new IntersectionObserver(moves=>{
for(const {isIntersecting,target} of moves)past[isIntersecting?'add':'delete'](target);
if('live' in story.dataset)return;
const now=scenes.findLast(scene=>past.has(scene))??scenes[0];
for(const scene of scenes)scene.toggleAttribute('data-now',scene===now)},{rootMargin:'99999px 0px -50%'});
for(const scene of scenes)watch.observe(scene)}`;
