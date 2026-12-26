import { Fragment } from 'react';

import { repoFile, site } from '@/lib/site';

const steps = [
    {
        title: 'Install',
        body: (
            <>
                Download the{' '}
                <a href={`${site.repository}/releases/latest`} className="link-line text-fg">
                    latest release
                </a>
                , check it against its checksums, and extract it.
            </>
        ),
        code: ['shasum -a 256 -c', 'SHA256SUMS']
    },
    {
        title: 'Configure',
        body: 'Start from the example file, add your GitHub App, and validate it.',
        code: ['fleet config validate', 'fleet.json']
    },
    {
        title: 'Provision',
        body: 'See the plan first. Applying it asks for a confirmation and a reason.',
        code: ['fleet scale-sets provision', '--config fleet.json']
    },
    {
        title: 'Verify',
        body: 'Ask the host if it is ready before you send it any work.',
        code: ['fleet status', '--require-ready']
    }
];

const guides = [
    { label: 'macOS guide', href: repoFile('INSTALL.md') },
    { label: 'Linux guide', href: repoFile('INSTALL-linux.md') },
    { label: 'CLI reference', href: repoFile('docs/CLI.md') },
    { label: 'Operations', href: repoFile('docs/OPERATIONS.md') },
    { label: 'Security', href: repoFile('docs/SECURITY.md') }
];

/** The steps are drawn as the four walls of an unfolded box. */
export const QuickStart = () => (
    <section aria-labelledby="quick-start" className="py-20 sm:py-28">
        <div className="sheet-wrap">
            <div className="grid gap-6 lg:grid-cols-[1.25fr_1fr] lg:items-end">
                <h2 id="quick-start" className="sheet-title">
                    Some assembly required.
                </h2>
                <p className="max-w-xl text-lg leading-relaxed text-pretty text-fg-muted">
                    You need an Apple silicon Mac with Tart, or a Linux machine with Podman, and a GitHub App on the repositories you want
                    to serve.
                </p>
            </div>
            <ol className="net mt-14">
                {steps.map((step, index) => (
                    <li key={step.title}>
                        <span aria-hidden="true" className="font-display text-6xl font-bold tracking-tighter text-accent-text">
                            {index + 1}
                        </span>
                        <h3 className="font-display text-2xl font-semibold tracking-tight">{step.title}</h3>
                        <p className="leading-relaxed text-pretty text-fg-muted">{step.body}</p>
                        <code className="net-code">
                            {step.code.map(part => (
                                <Fragment key={part}>
                                    <span>{part}</span>{' '}
                                </Fragment>
                            ))}
                        </code>
                    </li>
                ))}
            </ol>
            <div className="mt-14 flex flex-wrap items-center gap-x-8 gap-y-4">
                <a href={`${site.repository}#quickstart`} className="button-solid">
                    Follow the quick start
                </a>
                <nav aria-label="Guides">
                    <ul className="flex flex-wrap gap-x-6">
                        {guides.map(guide => (
                            <li key={guide.href}>
                                <a
                                    href={guide.href}
                                    className="inline-block py-3 text-fg-muted underline-offset-4 hover:text-fg hover:underline"
                                >
                                    {guide.label}
                                </a>
                            </li>
                        ))}
                    </ul>
                </nav>
            </div>
        </div>
    </section>
);
