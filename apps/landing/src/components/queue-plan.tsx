'use client';

import { useSyncExternalStore } from 'react';

import { playground } from '@/lib/demo';
import { FIRST_READING } from '@/stage/playground';
import { GIB_PER_UNIT, HOST } from '@/stage/shapes';

const SIDE = HOST.cpu;
const LINES = Array.from({ length: SIDE + 1 }, (_, line) => `M${line} 0V${SIDE}M0 ${line}H${SIDE}`).join('');

/** The mat from above, for readers who see the printed scenes. It follows the same scheduler as the panel. */
export const QueuePlan = () => {
    const { holding, draft, usage } = useSyncExternalStore(playground.subscribe, playground.read, () => FIRST_READING);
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
    const draftDepth = draft.memory / GIB_PER_UNIT;

    return (
        <div className="still plan" aria-hidden="true">
            <svg viewBox="-1.2 -5 19 19" className="size-full">
                <rect x={-0.8} y={-0.8} width={SIDE + 1.6} height={SIDE + 1.6} rx={1.1} className="plan-mat" />
                <path d={LINES} className="plan-lines" />
                {boxes.map(({ shape, x, y, depth }, index) => (
                    <g key={`${index}-${shape.label}`}>
                        <rect x={x} y={y} width={shape.cpu} height={depth} className="plan-box" />
                        <text x={x + shape.cpu / 2} y={y + depth / 2} fontSize={Math.min(shape.cpu * 0.36, 1.5)} className="plan-name">
                            {shape.name}
                        </text>
                    </g>
                ))}
                <rect
                    x={usage.cpu}
                    y={SIDE - usage.memory / GIB_PER_UNIT - draftDepth}
                    width={draft.cpu}
                    height={draftDepth}
                    className="plan-draft"
                />
            </svg>
        </div>
    );
};
