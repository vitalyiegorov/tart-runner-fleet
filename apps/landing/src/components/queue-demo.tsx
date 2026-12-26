'use client';

import type { Reading } from '@/stage/playground';

import { YourSize } from '@/components/your-size';
import { playground } from '@/lib/demo';
import { useFocusWithin } from '@/lib/use-focus-within';
import { useReading } from '@/lib/use-reading';
import { MAX_WAITING, missing } from '@/stage/playground';
import { HOST } from '@/stage/shapes';

const explain = (reading: Reading): string => {
    const { isAged, next, making, draft, isProbeFresh } = reading;
    if (!isProbeFresh) {
        return 'The host went quiet. Running jobs carry on, but nothing new starts and nothing else is deleted.';
    }
    if (next !== undefined) {
        const need = missing(reading, next);
        const wait = need === '' ? `The ${next.name} job is next.` : `The ${next.name} job waits for ${need}.`;
        return isAged ? `${wait} Nothing may overtake it now.` : wait;
    }
    if (making !== undefined) {
        return `A machine is being made for ${making.name}.`;
    }
    const need = missing(reading, draft);
    return need === '' ? `There is room for ${draft.name}. It would start at once.` : `${draft.name} would have to wait for ${need}.`;
};

/** The controls of the playable scene. The picture and this panel read the same scheduler. */
export const QueueDemo = () => {
    const reading = useReading();
    const { usage, waiting, isProbeFresh } = reading;
    const { live, handlers } = useFocusWithin();

    return (
        <div className="queue" {...handlers}>
            <YourSize />
            <div className="queue-controls">
                <p role="status" aria-live={live} className="queue-status">
                    {explain(reading)}
                </p>
                <button
                    type="button"
                    className="button-solid w-full justify-center"
                    aria-disabled={waiting >= MAX_WAITING}
                    onClick={playground.add}
                >
                    Queue this job
                </button>
                <button type="button" role="switch" aria-checked={isProbeFresh} className="queue-probe" onClick={playground.toggleProbe}>
                    Host signal
                    <span aria-hidden="true" className="queue-state">
                        {isProbeFresh ? 'live' : 'lost'}
                    </span>
                    <span aria-hidden="true" className="switch-track">
                        <span className="switch-knob queue-knob" />
                    </span>
                </button>
                <p className="queue-gauges">
                    <b>{usage.cpu}</b> of {HOST.cpu} CPUs, <b>{usage.memory}</b> of {HOST.memory} GiB, <b>{usage.slots}</b> of {HOST.slots}{' '}
                    jobs
                    {waiting > 0 && (
                        <>
                            , <b>{waiting}</b> waiting
                        </>
                    )}
                </p>
            </div>
        </div>
    );
};
