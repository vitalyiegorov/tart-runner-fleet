import { SCENES } from './story-clock';

import type { Room } from './camera';

export interface Measure {
    /** Page offset at which each scene rests. */
    readonly stops: readonly number[];
    readonly rooms: readonly Room[];
    readonly isTall: boolean;
}

/** The height of the header, in pixels. */
export const HEADER = 72;
export const TALL_BREAK = 900;
/** Where `story.css` puts the words beside the picture instead of under it. */
const BESIDE = '(min-width: 900px), (orientation: landscape) and (max-height: 640px)';
/** The whole window. */
export const OPEN: Room = { x: 0, y: 0, halfWidth: 1, halfHeight: 1 };

/** The half of the window the copy leaves free: beside it on wide screens, above it on tall ones. */
const roomOf = (scene: HTMLElement, height: number, isTall: boolean): Room => {
    const copy = scene.querySelector<HTMLElement>('[data-copy]');
    if (copy === null) {
        return OPEN;
    }
    const width = scene.clientWidth;
    if (isTall) {
        const bottom = Math.max(copy.offsetTop - 24, HEADER + 120);
        return { x: 0, y: 1 - (HEADER + bottom) / height, halfWidth: 1, halfHeight: (bottom - HEADER) / height };
    }
    const left = copy.offsetLeft;
    const right = left + copy.offsetWidth;
    const isCopyFirst = left < width - right;
    const from = isCopyFirst ? right : 0;
    const to = isCopyFirst ? width : left;
    return { x: (from + to) / width - 1, y: -HEADER / 2 / height, halfWidth: (to - from) / width, halfHeight: (height - HEADER) / height };
};

export const measureStory = (story: HTMLElement, height: number): Measure => {
    const scenes = SCENES.map(name => story.querySelector<HTMLElement>(`[data-scene="${name}"]`));
    const isTall = !window.matchMedia(BESIDE).matches;
    const top = story.getBoundingClientRect().top + window.scrollY;
    return {
        isTall,
        stops: scenes
            .map(scene => (scene === null ? top : top + scene.offsetTop + Math.max(0, (scene.offsetHeight - height) / 2)))
            .with(0, top),
        rooms: scenes.map(scene => (scene === null ? OPEN : roomOf(scene, height, isTall)))
    };
};

/** Scroll offset to story progress: whole numbers are scenes at rest. */
export const progressAt = (stops: readonly number[], scroll: number): number => {
    const next = stops.findIndex(stop => stop > scroll);
    if (next === 0) {
        return 0;
    }
    if (next === -1) {
        return stops.length - 1;
    }
    const from = stops[next - 1] ?? 0;
    return next - 1 + (scroll - from) / ((stops[next] ?? from + 1) - from);
};
