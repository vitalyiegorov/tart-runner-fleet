'use client';

import type { Shape } from '@/stage/shapes';
import type { ReactNode } from 'react';

import { useReading } from '@/lib/use-reading';
import { FIRST_READING, missing } from '@/stage/playground';
import { GIB_PER_UNIT, HOST } from '@/stage/shapes';

const SIDE = HOST.cpu;
const LINES = Array.from({ length: SIDE + 1 }, (_, line) => `M${line} 0V${SIDE}M0 ${line}H${SIDE}`).join('');

/** The mat from above, with boxes corner to corner. */
const Plan = ({ holding, children }: { holding: readonly Shape[]; children?: ReactNode }) => {
    const boxes = holding.map((shape, index) => {
        const before = holding.slice(0, index);
        const depth = shape.memory / GIB_PER_UNIT;
        return {
            shape,
            depth,
            x: before.reduce((sum, { cpu }) => sum + cpu, 0),
            y: SIDE - depth - before.reduce((sum, { memory }) => sum + memory / GIB_PER_UNIT, 0)
        };
    });
    return (
        <div className="still plan" aria-hidden="true">
            <svg viewBox="-1.2 -5 19 19" className="size-full">
                <rect x={-0.8} y={-0.8} width={SIDE + 1.6} height={SIDE + 1.6} rx={1.1} className="plan-mat" />
                <path d={LINES} className="plan-lines" />
                {boxes.map(({ shape, x, y, depth }) => (
                    <g key={x}>
                        <rect x={x} y={y} width={shape.cpu} height={depth} className="plan-box" />
                        <text
                            x={x + shape.cpu / 2}
                            y={y + depth / 2}
                            fontSize={Math.min(shape.cpu * 0.36, depth * 0.8, 1.5)}
                            className="plan-name"
                        >
                            {shape.name}
                        </text>
                    </g>
                ))}
                {children}
            </svg>
        </div>
    );
};

/** The queue for readers who see the printed scenes. It follows the same scheduler as the panel. */
export const QueuePlan = () => {
    const reading = useReading();
    const { holding, draft, usage } = reading;
    const depth = draft.memory / GIB_PER_UNIT;

    return (
        <Plan holding={holding}>
            <rect
                x={usage.cpu}
                y={SIDE - usage.memory / GIB_PER_UNIT - depth}
                width={draft.cpu}
                height={depth}
                className={missing(reading, draft) === '' ? 'plan-draft plan-fits' : 'plan-draft'}
            />
        </Plan>
    );
};

/** The printed label scene shows one size; once the reader sets another, the plan takes over. */
export const LabelStill = ({ printed }: { printed: ReactNode }) => {
    const { draft } = useReading();
    return draft.label === FIRST_READING.draft.label ? printed : <Plan holding={[draft]} />;
};
