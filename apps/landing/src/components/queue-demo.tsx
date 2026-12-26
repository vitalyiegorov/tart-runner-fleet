'use client';

import { useSyncExternalStore } from 'react';

import type { Reading } from '@/stage/playground';

import { RunsOn } from '@/components/runs-on';
import { playground } from '@/lib/demo';
import { FIRST_READING, MAX_WAITING, fitsNow } from '@/stage/playground';
import { CPU_CHOICES, HOST, MEMORY_CHOICES, declareShape } from '@/stage/shapes';

const explain = (reading: Reading): string => {
    const { verdict, waiting, isProbeFresh } = reading;
    if (!isProbeFresh) {
        return 'The host went quiet. Running jobs carry on, but nothing new starts and nothing is deleted.';
    }
    if (verdict === 'aged') {
        return 'The oldest job has waited long enough. Nothing may overtake it now.';
    }
    if (verdict === 'waiting-fit') {
        return waiting === 1 ? 'One job waits until its whole shape fits.' : `${waiting} jobs wait until their whole shape fits.`;
    }
    if (verdict === 'starting') {
        return 'A machine is being made for this job.';
    }
    return fitsNow(reading) ? 'There is room for this one. It starts at once.' : 'This one is too big for the room left. It will wait.';
};

const Gauge = ({ label, used, total }: { label: string; used: number; total: number }) => (
    <div className="flex items-baseline gap-2">
        <dt className="text-fg-muted">{label}</dt>
        <dd className="font-mono tabular-nums">
            {used} / {total}
        </dd>
    </div>
);

interface StepperProps {
    label: string;
    value: number;
    choices: readonly number[];
    onChange: (value: number) => void;
}

const Stepper = ({ label, value, choices, onChange }: StepperProps) => {
    const at = choices.indexOf(value);
    const less = choices[at - 1];
    const more = choices[at + 1];
    return (
        <div role="group" aria-label={label} className="stepper">
            <button
                type="button"
                aria-label={`Less ${label}`}
                disabled={less === undefined}
                onClick={() => {
                    onChange(less ?? value);
                }}
            >
                −
            </button>
            <output>
                {value} <span>{label}</span>
            </output>
            <button
                type="button"
                aria-label={`More ${label}`}
                disabled={more === undefined}
                onClick={() => {
                    onChange(more ?? value);
                }}
            >
                +
            </button>
        </div>
    );
};

/** The controls of the playable scene. The picture and this panel read the same scheduler. */
export const QueueDemo = () => {
    const reading = useSyncExternalStore(playground.subscribe, playground.read, () => FIRST_READING);
    const { usage, waiting, isProbeFresh, draft } = reading;

    return (
        <div className="queue">
            <RunsOn shape={draft} />
            <div className="queue-controls">
                <div className="grid grid-cols-2 gap-2">
                    <Stepper
                        label="CPU"
                        value={draft.cpu}
                        choices={CPU_CHOICES}
                        onChange={cpu => {
                            playground.choose(declareShape(cpu, draft.memory));
                        }}
                    />
                    <Stepper
                        label="GiB"
                        value={draft.memory}
                        choices={MEMORY_CHOICES}
                        onChange={memory => {
                            playground.choose(declareShape(draft.cpu, memory));
                        }}
                    />
                </div>
                <div className="mt-2 grid grid-cols-2 gap-2">
                    <button
                        type="button"
                        className="button-solid justify-center"
                        disabled={waiting >= MAX_WAITING}
                        onClick={playground.add}
                    >
                        Queue this job
                    </button>
                    <button
                        type="button"
                        role="switch"
                        aria-checked={isProbeFresh}
                        className="queue-probe"
                        onClick={playground.toggleProbe}
                    >
                        Host signal
                        <span aria-hidden="true" className="queue-lamp">
                            {isProbeFresh ? 'live' : 'lost'}
                        </span>
                    </button>
                </div>
                <p role="status" className="queue-status">
                    {explain(reading)}
                </p>
            </div>
            <dl className="queue-gauges">
                <Gauge label="CPU" used={usage.cpu} total={HOST.cpu} />
                <Gauge label="GiB" used={usage.memory} total={HOST.memory} />
                <Gauge label="Slots" used={usage.slots} total={HOST.slots} />
            </dl>
        </div>
    );
};
