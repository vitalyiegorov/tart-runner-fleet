/**
 * The words of every scene stand in the window all along, most of them faded out. A control among those would
 * take the focus unseen, so its scene comes back on stage. Not when the window hands the focus back to where it
 * was: that reader has scrolled on.
 */
export const revealFocus = (signal: AbortSignal) => {
    let left: EventTarget | null = null;
    document.addEventListener(
        'focusout',
        ({ target }) => {
            left = document.hasFocus() ? null : target;
        },
        { signal }
    );
    document.addEventListener(
        'focusin',
        ({ target }) => {
            const copy = target instanceof Element && target.matches(':focus-visible') ? target.closest('.scene-copy') : null;
            if (target !== left && copy !== null && getComputedStyle(copy).opacity !== '1') {
                copy.closest('.scene')?.scrollIntoView({ behavior: 'instant' });
            }
        },
        { signal }
    );
};
