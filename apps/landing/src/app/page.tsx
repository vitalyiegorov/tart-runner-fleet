import { Closing } from '@/components/closing';
import { CutOut } from '@/components/cut-out';
import { Promises } from '@/components/promises';
import { QuickStart } from '@/components/quick-start';
import { SiteHeader } from '@/components/site-header';
import { Story } from '@/components/story';
import { Trade } from '@/components/trade';
import { UkraineSection } from '@/components/ukraine';

const HomePage = () => (
    <>
        <SiteHeader />
        <main id="main" tabIndex={-1} className="outline-none">
            <Story />
            <div className="sheet">
                <Promises />
                <Trade />
                <QuickStart />
                <UkraineSection />
            </div>
        </main>
        <Closing />
        <CutOut />
    </>
);

export default HomePage;
