import { useState } from 'react';

/** Whether the reader is at work in this part of the page. Only then should it speak up. */
export const useFocusWithin = () => {
    const [isWithin, setIsWithin] = useState(false);
    const handlers = {
        onFocus: () => {
            setIsWithin(true);
        },
        onBlur: () => {
            setIsWithin(false);
        }
    };
    return { live: isWithin ? ('polite' as const) : ('off' as const), handlers };
};
