import { clamp } from './ease';
import { MAX_BOXES } from './gl/shader-light';

import type { Pose } from './job';
import type { Labels } from './labels';

/** Packs the poses twice: per instance for the vertex shader, and as boxes for light and shade. */
export const pack = (poses: readonly Pose[], labels: Labels) => {
    const instances = new Float32Array(MAX_BOXES * 12);
    const places = new Float32Array(MAX_BOXES * 4);
    const states = new Float32Array(MAX_BOXES * 4);
    poses.slice(0, MAX_BOXES).forEach((pose, index) => {
        const gone = 1 - pose.burn;
        /* Its room is taken the moment it is called, and all of it once it stands. */
        const onMat = Math.max(0.45 * clamp((5.2 - pose.y) / 2.4), 1 - Math.max(pose.y, 0) / 2.4);
        instances.set(
            [
                pose.x,
                pose.y,
                pose.z,
                pose.turn,
                pose.width,
                pose.height,
                pose.depth,
                labels.codeOf(pose.sheet),
                pose.fold,
                pose.glow,
                pose.burn,
                pose.tilt
            ],
            index * 12
        );
        places.set([pose.x, pose.y, pose.z, onMat], index * 4);
        states.set(
            [
                pose.width / 2,
                pose.depth / 2,
                Math.max(pose.glow, pose.burn > 0 ? 0.55 * gone * Math.min(1, pose.burn * 6) : 0),
                gone * pose.fold
            ],
            index * 4
        );
    });
    return { instances, places, states };
};
