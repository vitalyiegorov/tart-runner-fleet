'use client';

import { Fragment } from 'react';

import type { Shape } from '@/stage/shapes';
import type { ReactNode } from 'react';

import { MARK_BAR, MARK_U } from '@/lib/brand';
import { useReading } from '@/lib/use-reading';
import { FIRST_READING, canStart } from '@/stage/playground';
import { GIB_PER_UNIT, HOST } from '@/stage/shapes';

const SIDE = HOST.cpu;
const MARKS = Array.from({ length: SIDE }, (_, index) => index + 1);
const LINES = Array.from({ length: SIDE + 1 }, (_, line) => `M${line} 0V${SIDE}M0 ${line}H${SIDE}`).join('');

interface PlanProps {
    holding: readonly Shape[];
    isStale?: boolean;
    children?: ReactNode;
}

/** The mat from above, with boxes corner to corner. */
const Plan = ({ holding, isStale = false, children }: PlanProps) => {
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
                <rect
                    x={-0.8}
                    y={-0.8}
                    width={SIDE + 2}
                    height={SIDE + 2}
                    rx={1.1}
                    className="plan-mat"
                    data-stale={isStale ? '' : undefined}
                />
                <path d={LINES} className="plan-lines" />
                {MARKS.map(mark => (
                    <Fragment key={mark}>
                        <text x={mark - 0.5} y={SIDE + 0.55} className="plan-mark">
                            {mark}
                        </text>
                        <text x={SIDE + 0.55} y={SIDE - mark + 0.5} className="plan-mark">
                            {mark * GIB_PER_UNIT}
                        </text>
                    </Fragment>
                ))}
                <g className="plan-spent">
                    {boxes.map(({ shape, x, y, depth }) => (
                        <path key={x} d={`M${x} 0h${shape.cpu}v${SIDE}h${-shape.cpu}zM0 ${y}h${SIDE}v${depth}h${-SIDE}z`} />
                    ))}
                </g>
                <path
                    d={`${MARK_U} ${MARK_BAR}`}
                    transform={`translate(${SIDE - 2.6} ${SIDE - 2.6}) scale(${2 / 64})`}
                    className="plan-logo"
                />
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
    const { holding, draft, usage, isProbeFresh } = reading;
    const depth = draft.memory / GIB_PER_UNIT;
    const doesFit = canStart(reading);

    return (
        <Plan holding={holding} isStale={!isProbeFresh}>
            <rect
                x={usage.cpu}
                y={SIDE - usage.memory / GIB_PER_UNIT - depth}
                width={draft.cpu}
                height={depth}
                className={doesFit ? 'plan-draft plan-fits' : 'plan-draft'}
            />
            {doesFit && (
                <text
                    x={usage.cpu + draft.cpu / 2}
                    y={SIDE - usage.memory / GIB_PER_UNIT - depth / 2}
                    fontSize={Math.min(draft.cpu * 0.2, depth * 0.5, 1.1)}
                    className="plan-name plan-free"
                >
                    {draft.name} fits
                </text>
            )}
        </Plan>
    );
};

/** The printed label scene shows one size; once the reader sets another, the plan takes over. */
export const LabelStill = ({ printed }: { printed: ReactNode }) => {
    const { draft } = useReading();
    return draft.label === FIRST_READING.draft.label ? printed : <Plan holding={[draft]} />;
};
