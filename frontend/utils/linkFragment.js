import {useLayoutEffect, useState} from 'react';

export function scrubLinkFragment() {
    const {hash, pathname, search} = window.location;
    if (hash) {
        window.history.replaceState(window.history.state, '', `${pathname}${search}`);
    }
}

export function useLinkKey(legacyPrefix) {
    const [linkKey] = useState(() => {
        const {hash, pathname} = window.location;
        if (hash) {
            return hash.slice(1);
        }
        if (legacyPrefix && pathname.startsWith(legacyPrefix)) {
            return pathname.slice(legacyPrefix.length).replace(/\/$/, '');
        }
        return '';
    });
    useLayoutEffect(scrubLinkFragment, []);
    return linkKey;
}
