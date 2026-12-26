'use client';

import { useState } from 'react';

import type { Shape } from '@/stage/shapes';

import { RunsOn, lineFor } from '@/components/runs-on';
import { playground } from '@/lib/demo';
import { useFocusWithin } from '@/lib/use-focus-within';
import { useReading } from '@/lib/use-reading';
import { CPU_CHOICES, MEMORY_CHOICES, declareShape } from '@/stage/shapes';

interface StepperProps {
    label: string;
    value: number;
    choices: readonly number[];
    onChange: (value: number) => void;
    /** The page has two sets of these. Only the one in use speaks. */
    live: 'polite' | 'off';
}

/** At its end a button stays focusable: one that went dead would drop the focus of whoever pressed it. */
const Stepper = ({ label, value, choices, onChange, live }: StepperProps) => {
    const at = choices.indexOf(value);
    const less = choices[at - 1];
    const more = choices[at + 1];
    return (
        <div role="group" aria-label={label} className="stepper">
            <button
                type="button"
                aria-label={`Less ${label}`}
                aria-disabled={less === undefined}
                onClick={() => {
                    onChange(less ?? value);
                }}
            >
                −
            </button>
            <output aria-live={live}>
                {value} <span>{label}</span>
            </output>
            <button
                type="button"
                aria-label={`More ${label}`}
                aria-disabled={more === undefined}
                onClick={() => {
                    onChange(more ?? value);
                }}
            >
                +
            </button>
        </div>
    );
};

/** The reader's own label. Its size runs through the whole page: the first box, the queue and the last line. */
export const YourSize = () => {
    const { draft } = useReading();
    const { live, handlers } = useFocusWithin();
    return (
        <>
            <RunsOn shape={draft} />
            <div className="steppers" {...handlers}>
                <Stepper
                    label="CPU"
                    value={draft.cpu}
                    choices={CPU_CHOICES}
                    live={live}
                    onChange={cpu => {
                        playground.choose(declareShape(cpu, draft.memory));
                    }}
                />
                <Stepper
                    label="GiB"
                    value={draft.memory}
                    choices={MEMORY_CHOICES}
                    live={live}
                    onChange={memory => {
                        playground.choose(declareShape(draft.cpu, memory));
                    }}
                />
            </div>
        </>
    );
};

/** The label they ended up with, ready to take along. */
export const YourLine = () => {
    const { draft } = useReading();
    const [copied, setCopied] = useState<Shape>();
    const line = lineFor(draft);
    const copy = async () => {
        try {
            await navigator.clipboard.writeText(line);
            setCopied(draft);
        } catch {
            /* The browser may refuse; the line can still be selected. */
        }
    };
    return (
        <div className="your-line" data-copied={copied === draft ? '' : undefined}>
            <RunsOn shape={draft} />
            <button
                type="button"
                className="your-line-copy"
                onClick={() => {
                    void copy();
                }}
            >
                {copied === draft ? 'Copied' : 'Copy'}
                <span className="sr-only"> your line</span>
            </button>
            <span aria-live="polite" className="sr-only">
                {copied === draft ? 'Copied' : ''}
            </span>
        </div>
    );
};

/** The size they set, filled into the comparison. */
export const OwnSize = () => {
    const { draft } = useReading();
    return (
        <span>
            <b>{draft.name}</b>, or any other shape you declare
        </span>
    );
};

/** Prints `CutOut`, the only thing the page puts on paper. */
export const PrintBox = () => {
    const { draft } = useReading();
    return (
        <button
            type="button"
            className="closing-link py-3"
            onClick={() => {
                window.print();
            }}
        >
            Print your {draft.name} box to fold
        </button>
    );
};
