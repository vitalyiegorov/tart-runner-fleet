import type { SceneName } from '@/stage/story-clock';
import type { ReactNode } from 'react';

import { GitHubIcon } from '@/components/icons';
import { QueueDemo } from '@/components/queue-demo';
import { StoryStage } from '@/components/story-stage';
import { site } from '@/lib/site';

const steps = ['plan', 'clone', 'boot', 'register', 'assign', 'drain', 'deregister', 'stop', 'delete'];

/** The same scene, printed. Shown when the live picture cannot run or motion is not wanted. */
const Still = ({ name }: { name: SceneName }) => (
    <div className="still" aria-hidden="true">
        <span className="still-day" style={{ backgroundImage: `url(/stills/${name}-day.avif)` }} />
        <span className="still-night" style={{ backgroundImage: `url(/stills/${name}-night.avif)` }} />
    </div>
);

interface SceneProps {
    name: SceneName;
    title: ReactNode;
    isEnd?: boolean;
    children: ReactNode;
}

const Scene = ({ name, title, isEnd = false, children }: SceneProps) => (
    <section aria-labelledby={name} data-scene={name} className={`scene scene-${name} ${isEnd ? 'scene-end' : ''}`}>
        <div className="scene-hold">
            <div className="scene-copy" data-copy>
                <h2 id={name} className="scene-title">
                    {title}
                </h2>
                {children}
            </div>
            <Still name={name} />
        </div>
    </section>
);

const Hero = () => (
    <section id="top" aria-labelledby="hero" data-scene="hero" className="scene scene-hero">
        <div className="scene-hold">
            <div className="scene-copy" data-copy>
                <h1 id="hero" className="scene-title scene-title-hero">
                    CI/CD, on your own terms.
                </h1>
                <p className="scene-body">
                    Unyoke runs GitHub Actions on Macs and Linux machines you own. Every job gets a fresh machine, sized to fit and gone
                    when the job is done.
                </p>
                <div className="mt-7 flex flex-wrap items-center gap-x-6 gap-y-3">
                    <a href={site.repository} className="button-solid">
                        <GitHubIcon />
                        View on GitHub
                    </a>
                    <a href={site.docs} className="link-line">
                        Read the docs
                    </a>
                </div>
            </div>
            <Still name="hero" />
        </div>
    </section>
);

export const Story = () => (
    <div className="story" data-still="" suppressHydrationWarning>
        <StoryStage />
        <Hero />
        <Scene name="label" title="The label is the size." isEnd>
            <p className="scene-body">
                <code>trf-macos-arm64-6x12</code> asks for six CPUs and twelve gigabytes, and the job gets exactly that: a Tart VM on Apple
                silicon, or a Podman container on Linux.
            </p>
        </Scene>
        <Scene name="throwaway" title="Keep the computer. Throw away the computer." isEnd>
            <p className="scene-body">
                Each job runs in a machine made for it. When the job ends, that machine is deleted, and nothing carries over to the next
                one.
            </p>
            <ol className="steps" aria-label="The life of a runner">
                {steps.map(step => (
                    <li key={step}>{step}</li>
                ))}
            </ol>
        </Scene>
        <Scene name="turn" title="Big jobs get their turn.">
            <p className="scene-body">
                Small jobs fill the gaps. Once a big one has waited long enough, nothing overtakes it, and the room it needs opens up.
            </p>
        </Scene>
        <Scene name="signal" title="No signal is not a yes.">
            <p className="scene-body">
                If the host stops reporting, Unyoke starts nothing and deletes nothing. The finished job on the mat stays there until there
                is fresh evidence that it can go.
            </p>
        </Scene>
        <Scene name="keep" title="Keep what is worth keeping.">
            <p className="scene-body">
                Add a Linux machine and it can hold your Actions cache, npm packages and artifacts on your own network. Pull requests read
                the cache but never write to it. It is all opt-in.
            </p>
        </Scene>
        <Scene name="queue" title="Now you run it.">
            <QueueDemo />
        </Scene>
    </div>
);
