import {StrictMode} from 'react';
import {act, render, screen} from '@testing-library/react';
import {afterEach, beforeEach, expect, it, vi} from 'vitest';
import AuditLogPanel from '../components/AuditLogPanel';
import ViewAuditLog from '../components/ViewAuditLog';

const auditKey = `t${'A'.repeat(20)}audit123`;
const ok = () => Response.json({status: 'ok', kind: 'text', successfulReads: 2, events: []});
let hidden;

beforeEach(() => {
    vi.spyOn(document, 'hidden', 'get').mockImplementation(() => hidden);
    hidden = false;
    vi.stubGlobal('fetch', vi.fn(async () => ok()));
});

afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    vi.useRealTimers();
    history.replaceState(null, '', '/');
});

const advance = (ms) => act(() => vi.advanceTimersByTimeAsync(ms));

async function startPolling(response = ok()) {
    vi.useFakeTimers();
    const request = Promise.withResolvers();
    fetch.mockImplementationOnce(async () => {
        request.resolve();
        return response;
    });
    const view = render(<AuditLogPanel auditLinkKey={auditKey} />);
    await act(async () => request.promise);
    return view;
}

it('captures the audit fragment once and loads the log without leaving it in history', async () => {
    history.replaceState({keep: 'state'}, '', `/a/?keep=1#${auditKey}`);
    render(<StrictMode><ViewAuditLog /></StrictMode>);

    expect(location.hash).toBe('');
    expect(location.search).toBe('?keep=1');
    expect(history.state).toEqual({keep: 'state'});
    expect(await screen.findByText('Access events')).toBeInTheDocument();
});

it('polls every 15 seconds when visible and pauses while hidden', async () => {
    await startPolling();
    await advance(14_999);
    expect(fetch).toHaveBeenCalledTimes(1);
    await advance(1);
    expect(fetch).toHaveBeenCalledTimes(2);

    act(() => {
        hidden = true;
        document.dispatchEvent(new Event('visibilitychange'));
    });
    await advance(90_000);
    expect(fetch).toHaveBeenCalledTimes(2);

    act(() => {
        hidden = false;
        document.dispatchEvent(new Event('visibilitychange'));
    });
    await advance(0);
    expect(fetch).toHaveBeenCalledTimes(3);
});

it('backs off after failed or throttled requests, caps the delay, and resets after recovery', async () => {
    const view = await startPolling(new Response(null, {status: 429}));
    fetch.mockRejectedValueOnce(new Error('offline'));
    fetch.mockResolvedValueOnce(new Response(null, {status: 429}));
    fetch.mockResolvedValueOnce(new Response(null, {status: 503}));

    for (const [index, delay] of [30_000, 60_000, 120_000, 120_000, 15_000].entries()) {
        await advance(delay - 1);
        expect(fetch).toHaveBeenCalledTimes(index + 1);
        await advance(1);
        expect(fetch).toHaveBeenCalledTimes(index + 2);
    }
    expect(screen.getByText('Access events')).toBeInTheDocument();

    view.unmount();
    await advance(120_000);
    expect(fetch).toHaveBeenCalledTimes(6);
});

it('does not overlap pending requests and aborts them on unmount', async () => {
    const view = await startPolling();
    const pending = Promise.withResolvers();
    fetch.mockImplementationOnce(() => pending.promise);
    await advance(15_000);
    await advance(120_000);
    expect(fetch).toHaveBeenCalledTimes(2);
    const signal = fetch.mock.lastCall[1].signal;
    view.unmount();
    expect(signal.aborted).toBe(true);
    pending.resolve(ok());
});
