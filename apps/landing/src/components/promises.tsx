import type { ReactNode } from 'react';

import { adr, repoFile } from '@/lib/site';

interface Pledge {
    record: string;
    href: string;
    title: string;
    body: ReactNode;
}

const promises: Pledge[] = [
    {
        record: '0010',
        href: adr('0010-ephemeral-guest-shutdown'),
        title: 'One job, one machine.',
        body: 'The runner registers just in time, takes one job, and shuts its own machine down.'
    },
    {
        record: '0042',
        href: adr('0042-a-destructive-premise-must-be-corroborated'),
        title: 'Nothing deleted on a guess.',
        body: 'Every destructive step needs fresh evidence from more than one place.'
    },
    {
        record: '0003',
        href: adr('0003-sqlite-outbox'),
        title: 'Restarts pick up where they left off.',
        body: 'Jobs, plans and pending work live in SQLite on the host. Each effect is safe to repeat.'
    },
    {
        record: '0011',
        href: adr('0011-atomic-production-updates'),
        title: 'Updates that undo themselves.',
        body: 'A new release waits for a quiet moment, proves it is healthy, and rolls back if it is not.'
    }
];

/** Claims set like a ledger. Each one is numbered by the decision record that defines it. */
export const Promises = () => (
    <section aria-labelledby="promises" className="py-20 sm:py-28">
        <div className="sheet-wrap">
            <div className="grid gap-6 lg:grid-cols-[1.25fr_1fr] lg:items-end">
                <h2 id="promises" className="sheet-title">
                    Every promise has a number.
                </h2>
                <p className="sheet-body max-w-xl text-lg leading-relaxed text-pretty text-fg-muted">
                    Each rule is a public decision record, with the reasoning behind it. Open one here, or{' '}
                    <a href={repoFile('docs/adr')} className="link-line text-fg">
                        browse them all
                    </a>
                    .
                </p>
            </div>
            <ul className="mt-12 border-t-2 border-fg sm:mt-14">
                {promises.map(promise => (
                    <li key={promise.record}>
                        <a href={promise.href} className="promise">
                            <span className="promise-number">
                                <span className="promise-kind">ADR</span>
                                {promise.record}
                            </span>
                            <span className="font-display text-2xl font-semibold tracking-tight text-balance sm:text-3xl">
                                {promise.title}
                            </span>
                            <span className="leading-relaxed text-pretty text-fg-muted">{promise.body}</span>
                        </a>
                    </li>
                ))}
            </ul>
        </div>
    </section>
);
