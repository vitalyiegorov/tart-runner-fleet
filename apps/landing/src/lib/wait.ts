/**
 * Runs before the first paint. A reader who will get the live picture gets its layout at once, with the
 * printed hero standing where the live one will appear. If that never comes, `StoryStage` puts the prints back.
 */
export const WAIT_SCRIPT = `if(window.WebGL2RenderingContext&&!matchMedia('(prefers-reduced-motion: reduce)').matches){const s=document.currentScript.parentElement;delete s.dataset.still;s.dataset.wait=''}`;
