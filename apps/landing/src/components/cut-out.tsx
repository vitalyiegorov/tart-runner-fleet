'use client';

import type { Shape } from '@/stage/shapes';

import { MARK_BAR, MARK_U } from '@/components/brand';
import { useReading } from '@/lib/use-reading';
import { boxHeight } from '@/stage/job';
import { GIB_PER_UNIT } from '@/stage/shapes';

/** The printable area of an A4 page on its side with a 12 mm margin, less the line of text under the net. */
const PAGE = { width: 273, height: 172 };
const TAB = 9;
const TURNS: Readonly<Record<string, number>> = { back: 180, left: 90, right: -90, front: 0 };

interface Panel {
    readonly key: string;
    readonly x: number;
    readonly y: number;
    readonly width: number;
    readonly height: number;
}

/** A cross like the one in the story: the lid in the middle, a wall on each edge, the base beyond the far wall. */
const layOut = (shape: Shape) => {
    const box = { width: shape.cpu, height: boxHeight(shape), depth: shape.memory / GIB_PER_UNIT };
    const across = box.width * 2 + box.height * 2;
    const scale = Math.min((PAGE.width - 2 * TAB) / across, (PAGE.height - 2 * TAB) / (box.depth + 2 * box.height));
    const [width, height, depth] = [box.width * scale, box.height * scale, box.depth * scale];
    const left = (PAGE.width - across * scale) / 2;
    const top = (PAGE.height - depth - 2 * height) / 2;
    const middle = left + height;
    const lid: Panel = { key: 'lid', x: middle, y: top + height, width, height: depth };
    const walls: readonly Panel[] = [
        { key: 'left', x: left, y: lid.y, width: height, height: depth },
        { key: 'right', x: middle + width, y: lid.y, width: height, height: depth },
        { key: 'back', x: middle, y: top, width, height },
        { key: 'front', x: middle, y: lid.y + depth, width, height }
    ];
    const base: Panel = { key: 'base', x: middle + width + height, y: lid.y, width, height: depth };
    return { lid, walls, base };
};

/** How far a tab narrows on each side; a short edge still keeps a third of its length. */
const taper = (edge: number): number => Math.min(TAB / 2, edge / 3);

/** Glue tabs: on both ends of the front and back walls, and on the three open edges of the base. */
const tabsOf = (walls: readonly Panel[], base: Panel): readonly string[] => [
    ...walls.slice(2).flatMap(({ x, y, width, height }) => {
        const slope = Math.min(TAB, height / 3);
        return [
            `M${x} ${y}l${-TAB} ${slope}v${height - 2 * slope}l${TAB} ${slope}z`,
            `M${x + width} ${y}l${TAB} ${slope}v${height - 2 * slope}l${-TAB} ${slope}z`
        ];
    }),
    `M${base.x} ${base.y}l${taper(base.width)} ${-TAB}h${base.width - 2 * taper(base.width)}l${taper(base.width)} ${TAB}z`,
    `M${base.x} ${base.y + base.height}l${taper(base.width)} ${TAB}h${base.width - 2 * taper(base.width)}l${taper(base.width)} ${-TAB}z`,
    `M${base.x + base.width} ${base.y}l${TAB} ${taper(base.height)}v${base.height - 2 * taper(base.height)}l${-TAB} ${taper(base.height)}z`
];

/** Where paper bends instead of parting: around the lid, between the last wall and the base, and at the root of each tab. */
const foldsOf = (lid: Panel, walls: readonly Panel[], base: Panel): string =>
    [
        `M${lid.x} ${lid.y}h${lid.width}v${lid.height}h${-lid.width}z`,
        ...walls.slice(2).map(({ x, y, width, height }) => `M${x} ${y}v${height}M${x + width} ${y}v${height}`),
        `M${base.x} ${base.y}h${base.width}v${base.height}h${-base.width}z`
    ].join('');

/** The same register marks as on the live lid, a fixed step in from its corners. */
const registerOf = ({ x, y, width, height }: Panel): string => {
    const inset = Math.min(width, height) * 0.115;
    const arm = inset * 0.3;
    return [x + inset, x + width - inset]
        .flatMap(left => [y + inset, y + height - inset].map(top => `M${left - arm} ${top}h${2 * arm}M${left} ${top - arm}v${2 * arm}`))
        .join('');
};

/** Each wall hangs from the lid by another edge, so its text is turned to read upright once it is folded down. */
const upright = (wall: string, x: number, y: number) => `rotate(${TURNS[wall] ?? 0} ${x} ${y})`;

/** The largest size at which the label fits along its wall and stays clear of the folds. A letter is 0.6 of its size wide. */
const labelSize = (label: string, [along, across]: readonly [number, number]) =>
    Math.min((along * 0.85) / (label.length * 0.6), across * 0.3);

/** Only on paper: the reader's box as a net to cut out, fold and glue. */
export const CutOut = () => {
    const { draft } = useReading();
    const { lid, walls, base } = layOut(draft);
    const centre = lid.x + lid.width / 2;
    const middle = lid.y + lid.height / 2;
    /* A narrow box is printed along its length, name and labels alike. */
    const isNarrow = lid.height > lid.width * 1.9;
    const size = isNarrow ? Math.min(lid.height * 0.2, lid.width * 0.45) : Math.min(lid.width * 0.3, lid.height * 0.4);
    const labelled = isNarrow ? walls.slice(0, 2) : walls.slice(2);
    const along = (x: number, y: number) => (isNarrow ? `rotate(-90 ${x} ${y})` : undefined);
    /* Below seven points the second line could not be read, and the walls say the same. */
    const hasLine = size * 0.2 >= 2.5;
    const mark = Math.min(base.width, base.height) * 0.5;

    return (
        <div className="cut-out" aria-hidden="true">
            <svg viewBox={`0 0 ${PAGE.width} ${PAGE.height}`}>
                {tabsOf(walls, base).map(tab => (
                    <path key={tab} d={tab} className="cut-out-tab" />
                ))}
                {[lid, ...walls, base].map(({ key, ...panel }) => (
                    <rect key={key} {...panel} className="cut-out-panel" />
                ))}
                <path d={foldsOf(lid, walls, base)} className="cut-out-crease" />
                <path d={foldsOf(lid, walls, base)} className="cut-out-fold" />
                <path d={registerOf(lid)} className="cut-out-panel" />
                <g transform={along(centre, middle)}>
                    <text x={centre} y={hasLine ? middle - size * 0.2 : middle} fontSize={size} className="cut-out-name">
                        {draft.name}
                    </text>
                    {hasLine && (
                        <text x={centre} y={middle + size * 0.55} fontSize={size * 0.2} className="cut-out-line">
                            {draft.cpu} CPU · {draft.memory} GiB
                        </text>
                    )}
                </g>
                {labelled.map(({ key, x, y, width, height }) => (
                    <text
                        key={key}
                        x={x + width / 2}
                        y={y + height / 2}
                        transform={upright(key, x + width / 2, y + height / 2)}
                        fontSize={labelSize(draft.label, isNarrow ? [height, width] : [width, height])}
                        className="cut-out-line"
                    >
                        {draft.label}
                    </text>
                ))}
                <path
                    d={`${MARK_U} ${MARK_BAR}`}
                    transform={`translate(${base.x + (base.width - mark) / 2} ${base.y + (base.height - mark) / 2}) scale(${mark / 64})`}
                />
            </svg>
            <p>Cut along the solid lines, fold along the dashed ones, glue the tabs. Runs until you throw it away. unyoke.dev</p>
        </div>
    );
};
