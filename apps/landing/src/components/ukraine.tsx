import { ArrowOutIcon } from '@/components/icons';

/** Come Back Alive, the fund for Ukraine's defenders. It answers scripts with a 403, so no link check can cover it. */
const DONATE_URL = 'https://savelife.in.ua/en/donate-en/';

const Flag = ({ className }: { className: string }) => (
    <svg viewBox="0 0 24 16" className={className} aria-hidden="true" focusable="false">
        <path fill="#0057b7" d="M0 0h24v8H0z" />
        <path fill="#ffd700" d="M0 8h24v8H0z" />
    </svg>
);

/** On the first screen only: it lies on the page, not in the window, and scrolls away with it. */
export const UkraineBadge = () => (
    <a href={DONATE_URL} target="_blank" rel="noopener noreferrer" className="ukraine-badge">
        <Flag className="h-3 w-4.5 rounded-xs" />
        Stand with Ukraine
        <span className="sr-only">: donate to Come Back Alive, opens in a new tab</span>
        <ArrowOutIcon />
    </a>
);

export const UkraineSection = () => (
    <section aria-labelledby="ukraine" className="pb-20 sm:pb-28">
        <div className="sheet-wrap">
            <div className="grid gap-x-6 gap-y-5 border-t-[1.5px] border-line pt-12 lg:grid-cols-[1.25fr_1fr] lg:items-baseline">
                <Flag className="h-6 w-9 rounded-xs lg:col-span-2" />
                <h2 id="ukraine" className="font-display text-3xl font-semibold tracking-tight sm:text-4xl">
                    russia must lose. <span className="inline-block">Ukraine must win.</span>
                </h2>
                <div>
                    <p className="max-w-xl text-lg leading-relaxed text-pretty text-fg-muted">
                        Ukraine is defending its people and its freedom.{' '}
                        <span className="inline-block">Every dollar helps its defenders.</span>
                    </p>
                    <a href={DONATE_URL} target="_blank" rel="noopener noreferrer" className="button-solid mt-6">
                        Donate to Come Back Alive
                        <span className="sr-only">, opens in a new tab</span>
                        <ArrowOutIcon />
                    </a>
                </div>
            </div>
        </div>
    </section>
);
