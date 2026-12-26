/**
 * Runs before the first paint. A reader who will get the live picture gets its layout at once, with the
 * printed hero standing where the live one will appear. If that fails, `StoryStage` puts the prints back;
 * if that takes too long, the timer does, for good.
 */
export const WAIT_SCRIPT = `if(window.WebGL2RenderingContext&&!matchMedia('(prefers-reduced-motion: reduce)').matches){const s=document.currentScript.parentElement.dataset;delete s.still;s.wait='';setTimeout(()=>{if(!('live' in s)){delete s.wait;s.still=''}},8000)}`;
