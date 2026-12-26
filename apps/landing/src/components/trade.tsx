import { HOST } from '@/stage/shapes';

const rows = [
    { topic: 'Compute', rented: 'Metered runner minutes', owned: 'Macs and Linux machines you already have' },
    { topic: 'Sizes', rented: 'The provider’s list', owned: 'Any CPU and memory shape you declare' },
    { topic: 'Cache and artifacts', rented: 'Hosted quotas, over the internet', owned: 'Your own disks, on your own network' },
    { topic: 'Workflows', rented: 'GitHub Actions', owned: 'Still GitHub Actions. You change one label' },
    { topic: 'Upkeep', rented: 'Theirs', owned: 'Yours: power, disks and capacity' }
];

/** The mat's CPU ruler, seen from straight above. */
const marks = Array.from({ length: HOST.cpu }, (_, index) => index + 1);

/** Rented against owned, including the part that gets harder. */
export const Trade = () => (
    <section aria-labelledby="trade" className="trade pb-20 sm:pb-24">
        <div className="sheet-wrap">
            <ol className="trade-ruler" aria-hidden="true">
                {marks.map(mark => (
                    <li key={mark}>{mark}</li>
                ))}
            </ol>
            <h2 id="trade" className="sheet-title">
                Your hardware. <span className="inline-block">The same GitHub Actions.</span>
            </h2>
            <table className="trade-table">
                <caption className="sr-only">Hosted runners compared with Unyoke on your own hardware</caption>
                <thead>
                    <tr>
                        <th scope="col">
                            <span className="sr-only">Topic</span>
                        </th>
                        <th scope="col">Hosted runners</th>
                        <th scope="col">Unyoke</th>
                    </tr>
                </thead>
                <tbody>
                    {rows.map(row => (
                        <tr key={row.topic}>
                            <th scope="row">{row.topic}</th>
                            <td data-side="Hosted">{row.rented}</td>
                            <td data-side="Unyoke">{row.owned}</td>
                        </tr>
                    ))}
                </tbody>
            </table>
        </div>
    </section>
);
