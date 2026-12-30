import type { SceneName } from '@/stage/story-clock';

import { stillFit } from '@/stage/still';

/** The same scene, printed. Shown until the live picture is ready, or for good when it cannot run or motion is not wanted. */
export const Still = ({ name }: { name: SceneName }) => (
    <div className="still" style={stillFit(name)} aria-hidden="true">
        <span className="still-day" style={{ backgroundImage: `url(/stills/${name}-day.avif)` }} />
        <span className="still-night" style={{ backgroundImage: `url(/stills/${name}-night.avif)` }} />
    </div>
);
