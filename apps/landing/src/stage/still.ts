import { PRINT, aim } from './camera';
import { OPEN } from './measure';
import { SHOTS } from './story-clock';

import type { Shot } from './camera';
import type { SceneName } from './story-clock';

type Fit = Readonly<Record<`--${string}`, string>>;

/** How a print must lie in the free room of the page to show the same as the live camera will. */
const fit = (taken: Shot, live: Shot, layout: 'beside' | 'above'): Fit => {
    const { aspect, margin } = PRINT;
    const { matrix } = aim({ ...taken, rise: -live.rise }, { ...OPEN, halfWidth: 1 / margin, halfHeight: 1 / margin }, aspect);
    /* What the live camera has in the middle of the room, its target or a point below it, belongs there in the print too. */
    const [x, y, , depth] = [0, 1, 2, 3].map(row =>
        live.target.reduce((sum, at, column) => sum + at * (matrix[column * 4 + row] ?? 0), matrix[12 + row] ?? 0)
    );
    const scale = 100 * margin * Math.max(taken.width, taken.height * aspect);
    return {
        [`--${layout}-width`]: `min(${(scale / live.width).toFixed(1)}cqw, ${(scale / live.height).toFixed(1)}cqh)`,
        [`--${layout}-x`]: (0.5 + (x ?? 0) / (depth ?? 1) / 2).toFixed(4),
        [`--${layout}-y`]: ((0.5 - (y ?? 0) / (depth ?? 1) / 2) / aspect).toFixed(4)
    };
};

export const stillFit = (name: SceneName): Fit => ({
    ...fit(SHOTS[name].wide, SHOTS[name].wide, 'beside'),
    ...fit(SHOTS[name].wide, SHOTS[name].tall, 'above')
});
