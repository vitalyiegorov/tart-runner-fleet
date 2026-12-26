'use client';

import { flipLights } from '@/lib/theme';

/** The light switch. Its two faces follow the colour scheme in CSS, so it is right before any script runs. */
export const LightsSwitch = () => (
    <button
        type="button"
        onClick={flipLights}
        aria-label="Lights: switch between day and night"
        className="group inline-flex h-11 items-center gap-2.5 rounded-full px-2 text-sm font-medium"
    >
        <span className="hidden sm:inline">Lights</span>
        <span aria-hidden="true" className="lights-track">
            <span className="lights-knob" />
        </span>
    </button>
);
