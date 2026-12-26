const STORAGE_KEY = 'unyoke-lights';

/** Restores a remembered choice before the first paint. Without one the system decides. */
export const THEME_SCRIPT = `try{const t=localStorage.getItem('${STORAGE_KEY}');if(t==='light'||t==='dark')document.documentElement.dataset.theme=t}catch{}`;

export const DARK = '(prefers-color-scheme: dark)';

/** The reader's own choice, or else the system's. */
export const isNight = (): boolean => {
    const { theme } = document.documentElement.dataset;
    return theme === undefined ? window.matchMedia(DARK).matches : theme === 'dark';
};

/** Flips the room between day and night and remembers it. */
export const flipLights = () => {
    const root = document.documentElement;
    const next = isNight() ? 'light' : 'dark';
    root.dataset.theme = next;
    const ground = getComputedStyle(root).getPropertyValue(`--ground-${next}`);
    document.querySelectorAll('meta[name="theme-color"]').forEach(meta => {
        meta.setAttribute('content', ground);
    });
    try {
        localStorage.setItem(STORAGE_KEY, next);
    } catch {
        /* Private windows may refuse storage; the switch still works for this page. */
    }
};
