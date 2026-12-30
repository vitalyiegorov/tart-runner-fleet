import { aim } from './camera';
import { OPEN } from './measure';
import { SHOTS } from './story-clock';

import type { Shot } from './camera';
import type { SceneName } from './story-clock';

/** How the printed scenes were taken; see `docs/BRAND.md`. */
const ASPECT = 4 / 3;
const MARGIN = 1.28;

type Fit = Readonly<Record<`--${string}`, string>>;

/** How a print must lie in the free room of the page to show the same as the live camera will. */
const fit = (taken: Shot, live: Shot, layout: 'beside' | 'above'): Fit => {
    const { matrix } = aim({ ...taken, width: taken.width * MARGIN, height: taken.height * MARGIN }, OPEN, ASPECT);
    /* The live camera has its target in the middle of the room, so that point of the print belongs there. */
    const [x, y, , depth] = [0, 1, 2, 3].map(row =>
        live.target.reduce((sum, at, column) => sum + at * (matrix[column * 4 + row] ?? 0), matrix[12 + row] ?? 0)
    );
    const scale = 100 * MARGIN * Math.max(taken.width, taken.height * ASPECT);
    return {
        [`--${layout}-width`]: `min(${(scale / live.width).toFixed(1)}cqw, ${(scale / live.height).toFixed(1)}cqh)`,
        [`--${layout}-x`]: (0.5 + (x ?? 0) / (depth ?? 1) / 2).toFixed(4),
        [`--${layout}-y`]: ((0.5 - (y ?? 0) / (depth ?? 1) / 2) / ASPECT).toFixed(4)
    };
};

export const stillFit = (name: SceneName): Fit => ({
    ...fit(SHOTS[name].wide, SHOTS[name].wide, 'beside'),
    ...fit(SHOTS[name].wide, SHOTS[name].tall, 'above')
});
