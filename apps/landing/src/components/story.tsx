import type { SceneName } from '@/stage/story-clock';
import type { ReactNode } from 'react';

import { GitHubIcon } from '@/components/icons';
import { QueueDemo } from '@/components/queue-demo';
import { LabelStill, QueuePlan } from '@/components/queue-plan';
import { StoryStage } from '@/components/story-stage';
import { YourSize } from '@/components/your-size';
import { site } from '@/lib/site';
import { WAIT_SCRIPT } from '@/lib/wait';
import { WORDS_SCRIPT } from '@/lib/words';

const steps = ['plan', 'clone', 'boot', 'register', 'assign', 'drain', 'deregister', 'stop', 'delete'];

/** The same scene, printed. Shown when the live picture cannot run or motion is not wanted. */
const Still = ({ name }: { name: SceneName }) => (
    <div className="still" aria-hidden="true">
        <span className="still-day" style={{ backgroundImage: `url(/stills/${name}-day.avif)` }} />
        <span className="still-night" style={{ backgroundImage: `url(/stills/${name}-night.avif)` }} />
    </div>
);

/** Where the page stands when it rests in a scene. A mark of its own, because a scene is taller than the window. */
const Rest = () => <span className="scene-rest" />;

interface SceneProps {
    name: SceneName;
    title: ReactNode;
    still?: ReactNode;
    children: ReactNode;
}

const Scene = ({ name, title, still, children }: SceneProps) => (
    <section id={name} aria-labelledby={`${name}-title`} data-scene={name} className={`scene scene-${name}`} suppressHydrationWarning>
        <Rest />
        <div className="scene-track">
            <div className="scene-hold">
                <div className="scene-copy" data-copy>
                    <h2 id={`${name}-title`} className="scene-title">
                        {title}
                    </h2>
                    {children}
                </div>
                {still ?? <Still name={name} />}
            </div>
        </div>
    </section>
);

const Hero = () => (
    <section id="top" aria-labelledby="hero" data-scene="hero" data-now="" className="scene scene-hero" suppressHydrationWarning>
        <Rest />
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
            </div>
        </div>
    </section>
);

export const Story = () => (
    <div className="story" data-still="" suppressHydrationWarning>
        <script dangerouslySetInnerHTML={{ __html: WAIT_SCRIPT }} />
        <StoryStage />
        <Hero />
        <Scene name="label" title="The label is the size." still={<LabelStill printed={<Still name="label" />} />}>
            <YourSize />
            <p className="scene-body">
                One line in your workflow orders the machine. Change it, and the box changes with it: it covers exactly that much of the
                host. <span className="scene-aside">On a Mac each job gets a Tart VM, on Linux a Podman container.</span>
            </p>
        </Scene>
        <Scene name="throwaway" title="Keep the computer. Throw away the computer.">
            <p className="scene-body">
                Your machine stays. The one made for the job is deleted when the job ends, with everything the job left in it.
            </p>
            <ol className="steps" aria-label="The life of a runner">
                {steps.map(step => (
                    <li key={step}>{step}</li>
                ))}
            </ol>
        </Scene>
        <Scene name="turn" title="Big jobs get their turn.">
            <p className="scene-body">
                Every core and every gigabyte is given out once, so a job starts only when both still fit. Small ones fill the gaps, until a
                big one has waited long enough. Then nothing overtakes it.
            </p>
        </Scene>
        <Scene name="signal" title="No signal is not a yes.">
            <p className="scene-body">
                The big job has finished, but the host has gone quiet. The small one runs on. Unyoke starts nothing and deletes nothing
                until there is fresh evidence that it can.
            </p>
        </Scene>
        <Scene name="keep" title="Keep what is worth keeping.">
            <p className="scene-body">
                Add a Linux machine and it can hold your Actions cache, npm packages and artifacts on your own network. Pull requests read
                the cache but never write to it. It is all opt-in.
            </p>
        </Scene>
        <Scene name="queue" title="Now you run it." still={<QueuePlan />}>
            <QueueDemo />
        </Scene>
        <script dangerouslySetInnerHTML={{ __html: WORDS_SCRIPT }} />
    </div>
);
