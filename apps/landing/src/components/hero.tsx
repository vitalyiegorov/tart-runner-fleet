import { GitHubIcon } from '@/components/icons';
import { Still } from '@/components/still';
import { UkraineBadge } from '@/components/ukraine';
import { site } from '@/lib/site';

/** Says that the page goes on, until the reader has found out; see `WAIT_SCRIPT`. */
const ScrollCue = () => (
    <p className="scroll-cue" aria-hidden="true">
        Scroll
        <svg viewBox="0 0 16 16" fill="none" stroke="currentColor" strokeWidth="2">
            <path d="m3 5.5 5 5 5-5" />
        </svg>
    </p>
);

export const Hero = () => (
    <section id="top" aria-labelledby="hero" data-scene="hero" data-now="" className="scene scene-hero" suppressHydrationWarning>
        <span className="scene-rest" />
        <UkraineBadge />
        <div className="scene-track">
            <div className="scene-hold">
                <div className="scene-copy" data-copy>
                    <h1 id="hero" className="scene-title scene-title-hero">
                        <span>CI/CD,</span> <span>on your</span> <span>own terms.</span>
                    </h1>
                    <p className="scene-body">
                        Run your GitHub Actions jobs on Macs and Linux machines you own. Each job gets a fresh VM or container, sized to its
                        label and deleted when it finishes.
                    </p>
                    <div className="mt-7 flex flex-wrap items-center gap-x-5 gap-y-3">
                        <a href={site.repository} className="button-solid">
                            <GitHubIcon />
                            View on GitHub
                        </a>
                        <a href="#queue" className="link-line">
                            Try the scheduler
                        </a>
                    </div>
                </div>
                <Still name="hero" />
                <ScrollCue />
            </div>
        </div>
    </section>
);
