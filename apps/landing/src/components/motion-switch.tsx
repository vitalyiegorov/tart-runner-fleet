'use client';

import { useState } from 'react';

/** Pauses the live picture. Hidden while there is none; the story reads the attribute it writes. */
export const MotionSwitch = () => {
    const [isPaused, setIsPaused] = useState(false);

    return (
        <button
            type="button"
            className="motion-switch size-11 place-items-center hover:text-accent-text"
            aria-pressed={isPaused}
            aria-label="Pause the animation"
            title={isPaused ? 'Play' : 'Pause'}
            onClick={() => {
                document.documentElement.toggleAttribute('data-paused', !isPaused);
                setIsPaused(!isPaused);
            }}
        >
            <svg viewBox="0 0 16 16" className="size-5" fill="currentColor" aria-hidden="true">
                <path d={isPaused ? 'M4 2.5v11l9-5.5z' : 'M3.5 2.5h3v11h-3zm6 0h3v11h-3z'} />
            </svg>
        </button>
    );
};
