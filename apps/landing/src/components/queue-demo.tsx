'use client';

import { useSyncExternalStore } from 'react';

import type { Reading } from '@/stage/playground';

import { playground } from '@/lib/demo';
import { FIRST_READING, MAX_WAITING } from '@/stage/playground';
import { HOST, SHAPES } from '@/stage/shapes';

const choices = [SHAPES.small, SHAPES.medium, SHAPES.mac, SHAPES.giant];

const explain = ({ verdict, waiting, usage, isProbeFresh }: Reading): string => {
    if (!isProbeFresh) {
        return 'The host stopped reporting. Running jobs carry on; nothing new starts and nothing is deleted.';
    }
    if (verdict === 'aged') {
        return 'The oldest job has waited long enough. Nothing may overtake it now.';
    }
    if (verdict === 'waiting-fit') {
        return waiting === 1 ? 'One job waits until its whole shape fits.' : `${waiting} jobs wait until their whole shape fits.`;
    }
    if (verdict === 'running' && usage.slots === 0) {
        return 'A job is on its way.';
    }
    return verdict === 'idle' ? 'The mat is clear. Add a job.' : 'Every job that fits is running.';
};

const Gauge = ({ label, used, total }: { label: string; used: number; total: number }) => (
    <div className="flex items-baseline justify-between gap-3">
        <dt className="text-fg-muted">{label}</dt>
        <dd className="font-mono tabular-nums">
            {used} / {total}
        </dd>
    </div>
);

/** The controls of the playable scene. The picture and this panel read the same scheduler. */
export const QueueDemo = () => {
    const reading = useSyncExternalStore(playground.subscribe, playground.read, () => FIRST_READING);
    const { usage, waiting, isProbeFresh } = reading;

    return (
        <div className="queue mt-6">
            <fieldset disabled={waiting >= MAX_WAITING}>
                <legend className="text-sm text-fg-muted">Add a job</legend>
                <div className="mt-2 grid grid-cols-4 gap-2">
                    {choices.map(shape => (
                        <button
                            key={shape.label}
                            type="button"
                            className="queue-job"
                            onClick={() => {
                                playground.add(shape);
                            }}
                        >
                            <span className="sr-only">Add a job: </span>
                            <span className="font-display text-xl font-bold tracking-tight sm:text-2xl">{shape.name}</span>
                            <span className="text-xs text-fg-muted">{shape.isMac ? 'macOS' : 'Linux'}</span>
                        </button>
                    ))}
                </div>
            </fieldset>
            <button type="button" role="switch" aria-checked={isProbeFresh} className="queue-probe" onClick={playground.toggleProbe}>
                <span>Host is reporting</span>
                <span aria-hidden="true" className="queue-lamp" />
            </button>
            <dl className="mt-4 grid grid-cols-3 gap-x-6 text-sm">
                <Gauge label="CPU" used={usage.cpu} total={HOST.cpu} />
                <Gauge label="GiB" used={usage.memory} total={HOST.memory} />
                <Gauge label="Slots" used={usage.slots} total={HOST.slots} />
            </dl>
            <p role="status" className="mt-4 min-h-[3lh] text-[0.9375rem] leading-relaxed text-pretty sm:min-h-[2lh]">
                {explain(reading)}
            </p>
        </div>
    );
};
