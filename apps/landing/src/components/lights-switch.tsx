'use client';

import { useEffect } from 'react';

import { flipLights, paintBar } from '@/lib/theme';

/** The light switch. Its face and its name follow the colour scheme in CSS, so it is right before any script runs. */
export const LightsSwitch = () => {
    useEffect(() => {
        if (document.documentElement.dataset.theme !== undefined) {
            paintBar();
        }
    }, []);

    return (
        <button type="button" onClick={flipLights} className="inline-flex h-11 items-center gap-2.5 rounded-full px-2 text-sm font-medium">
            <span className="max-sm:sr-only">Night</span>
            <span className="lights-state sr-only">
                <span className="still-day">off</span>
                <span className="still-night">on</span>
            </span>
            <span aria-hidden="true" className="switch-track lights-track">
                <span className="switch-knob lights-knob" />
            </span>
        </button>
    );
};
