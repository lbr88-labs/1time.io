import React from 'react';
import {fireEvent, render, screen, waitFor} from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import {afterEach, beforeEach, describe, expect, it, vi} from 'vitest';

import App from './App';
import NewMessage from '../components/NewMessage';
import ShowNewLink from '../components/ShowNewLink';
import ViewSecretMessage from '../components/ViewSecretMessage';
import {Constants, decryptSecretMessage, encryptSecretMessage, getRandomString, hashSecretKey} from '../utils/util';

const mockClipboardWriteText = vi.fn();

beforeEach(() => {
    vi.clearAllMocks();
    mockClipboardWriteText.mockResolvedValue(undefined);
    window.history.pushState({}, '', '/');
    window.sessionStorage.clear();
    global.fetch = vi.fn().mockImplementation(async () => ({
        ok: true,
        json: async () => ({
            status: 'ok',
        }),
    }));
    window.scrollTo = vi.fn();
    Object.defineProperty(window.navigator, 'clipboard', {
        configurable: true,
        value: {
            writeText: mockClipboardWriteText,
        },
    });
});

afterEach(() => {
    vi.unstubAllEnvs();
});

describe('App shell', () => {
    it('rewrites the old file-sharing route to root and keeps file mode selected', async () => {
        vi.stubEnv('VITE_FILE_SHARING_ENABLED', 'true');
        window.history.pushState({}, '', '/secure-file-sharing/');

        render(<App />);

        expect(screen.getByText('Secure Handoff')).toBeInTheDocument();
        expect(screen.getByText('Encrypted one-time links')).toBeInTheDocument();
        expect(screen.getByText(/your file, end-to-end encrypted/i)).toBeInTheDocument();
        expect(document.title).toContain('Secure File Sharing');

        await waitFor(() => {
            expect(window.location.pathname).toBe('/');
        });
    });

    it('switches modes on the same page without changing the URL', async () => {
        vi.stubEnv('VITE_FILE_SHARING_ENABLED', 'true');
        const user = userEvent.setup();

        render(<App />);

        expect(screen.getByLabelText(/your secret message/i)).toBeInTheDocument();
        expect(window.location.pathname).toBe('/');

        await user.click(screen.getByRole('button', {name: /secure file sharing/i}));

        expect(screen.getByText(/your file, end-to-end encrypted/i)).toBeInTheDocument();
        expect(window.location.pathname).toBe('/');
        expect(window.sessionStorage.getItem('shareMode')).toBe('file');
    });

    it.each([undefined, 'TRUE'])('opens text mode for the old file route with flag %s', (flag) => {
        vi.stubEnv('VITE_FILE_SHARING_ENABLED', flag);
        window.sessionStorage.setItem('shareMode', 'file');
        window.history.replaceState({}, '', '/secure-file-sharing/');
        render(<App />);

        expect(screen.getByLabelText(/your secret message/i)).toBeInTheDocument();
        expect(screen.queryByRole('button', {name: /secure file sharing/i})).not.toBeInTheDocument();
        expect(document.title).toContain('Share Passwords Securely');
        expect(window.location.pathname).toBe('/');
    });

    it('does not restore disabled file mode on the home page', () => {
        vi.stubEnv('VITE_FILE_SHARING_ENABLED', 'false');
        window.sessionStorage.setItem('shareMode', 'file');
        render(<App />);

        expect(screen.getByRole('button', {name: 'Text Secret'})).toHaveAttribute('aria-pressed', 'true');
        expect(screen.queryByRole('button', {name: /secure file sharing/i})).not.toBeInTheDocument();
    });

    it('explains why a disabled file link will not open without calling the API', () => {
        vi.stubEnv('VITE_FILE_SHARING_ENABLED', 'false');
        window.history.replaceState({}, '', `/f/#${'A'.repeat(20)}testId123`);
        render(<App />);

        expect(screen.getByText('File sharing is disabled on this server.')).toBeInTheDocument();
        expect(document.title).toContain('File Sharing Disabled');
        expect(window.location.hash).toBe('');
        expect(fetch).not.toHaveBeenCalled();
    });

    it.each([['/about/', /small files/i], ['/privacy/', /encrypted file blobs/i]])(
        'omits file-sharing claims on %s when disabled', (path, fileCopy) => {
            vi.stubEnv('VITE_FILE_SHARING_ENABLED', 'false');
            window.history.replaceState({}, '', path);
            render(<App />);

            expect(screen.queryByText(fileCopy)).not.toBeInTheDocument();
        },
    );
});

describe('NewMessage component', () => {
    it('renders the message form with always-visible options', async () => {
        const user = userEvent.setup();

        render(<NewMessage />);

        const submitButton = screen.getByRole('button', {name: /create secret link/i});
        expect(submitButton).toBeDisabled();
        expect(screen.getByLabelText(/additional passphrase/i)).toBeInTheDocument();
        expect(screen.getByRole('button', {name: /generate one/i})).toBeInTheDocument();
        expect(screen.getByLabelText(/expire after/i)).toBeInTheDocument();
        expect(screen.getByLabelText(/allowed opens/i)).toBeInTheDocument();
        expect(screen.getByLabelText(/notify me when someone opens it/i)).toBeInTheDocument();

        await user.type(screen.getByLabelText(/your secret message/i), 'top secret');
        expect(submitButton).toBeEnabled();
    });

    it('submits a new secret and shows the generated link', async () => {
        const user = userEvent.setup();
        fetch.mockImplementation(async () => ({
            ok: true,
            json: async () => ({
                status: 'ok',
                newId: 'abc123',
            }),
        }));

        render(<NewMessage />);

        await user.type(screen.getByLabelText(/your secret message/i), 'ship it');
        await user.click(screen.getByRole('button', {name: /create secret link/i}));

        await waitFor(() => {
            expect(fetch.mock.calls.some(([url]) => url === '/api/saveSecret')).toBe(true);
        });

        const saveSecretCall = fetch.mock.calls.find(([url]) => url === '/api/saveSecret');
        expect(saveSecretCall).toEqual([
            '/api/saveSecret',
            expect.objectContaining({
                method: 'POST',
                headers: {
                    'Content-Type': 'application/json',
                },
                body: expect.any(String),
            }),
        ]);

        const requestPayload = JSON.parse(saveSecretCall[1].body);
        expect(requestPayload).toEqual(expect.objectContaining({
            secretMessage: expect.any(String),
            hashedKey: expect.any(String),
            duration: Constants.defaultDuration * 86400,
            auditEnabled: false,
            auditHashedKey: '',
            maxViews: 1,
        }));

        const linkInput = await screen.findByLabelText(/secret one-time link/i);
        expect(linkInput.value).toContain('/v/#');
        expect(linkInput.value).toContain('abc123');
    });

    it('shows a useful error when the server returns 413, even without a JSON body', async () => {
        const user = userEvent.setup();
        fetch.mockResolvedValue(new Response('Request Entity Too Large', {status: 413}));
        render(<NewMessage />);
        const input = screen.getByLabelText(/your secret message/i);
        fireEvent.change(input, {target: {value: 'Keep my draft'}});
        await user.click(screen.getByRole('button', {name: /create secret link/i}));

        expect(await screen.findByRole('alert')).toHaveTextContent('This secret is too large.');
        expect(input).toHaveValue('Keep my draft');
    });

    it('shows the character limit and will not submit an overlong secret', () => {
        render(<NewMessage />);
        const input = screen.getByLabelText(/your secret message/i);
        const submit = screen.getByRole('button', {name: /create secret link/i});
        expect(input).toHaveAttribute('maxlength', '32000');
        fireEvent.change(input, {target: {value: 'a'.repeat(32_000)}});
        expect(screen.getByText('32,000 / 32,000 characters')).toBeVisible();
        expect(submit).toBeEnabled();
        fireEvent.change(input, {target: {value: 'a'.repeat(32_001)}});
        expect(submit).toBeDisabled();
        fireEvent.submit(input.form);
        expect(fetch).not.toHaveBeenCalled();
    });

    it('masks the passphrase by default and lets the sender show and hide it', async () => {
        const user = userEvent.setup();
        render(<NewMessage />);
        const passphrase = screen.getByLabelText(/additional passphrase/i);
        expect(passphrase).toHaveAttribute('type', 'password');
        await user.type(passphrase, 'shared passphrase');
        await user.click(screen.getByRole('button', {name: 'Show passphrase'}));
        expect(passphrase).toHaveAttribute('type', 'text');
        expect(passphrase).toHaveValue('shared passphrase');
        await user.click(screen.getByRole('button', {name: 'Hide passphrase'}));
        expect(passphrase).toHaveAttribute('type', 'password');
    });
});

describe('ShowNewLink component', () => {
    it('displays the generated link without touching the clipboard automatically', async () => {
        render(<ShowNewLink newLink="http://localhost:3001/v/#AbCdEfGhIjKlMnOpQr-_testId123" onReset={vi.fn()} />);

        const linkInput = await screen.findByLabelText(/secret one-time link/i);
        expect(linkInput).toBeInTheDocument();
        expect(linkInput.value).toContain('/v/#');
        expect(linkInput.value).toContain('AbCdEfGhIjKlMnOpQr-_');
        expect(linkInput.value).toContain('testId123');
        expect(screen.getByRole('button', {name: /copy link/i})).toBeInTheDocument();
        expect(mockClipboardWriteText).not.toHaveBeenCalled();
    });

    it('loads the QR UI only after the user requests it', async () => {
        const user = userEvent.setup();

        render(
            <ShowNewLink
                newLink="http://localhost:3001/v/#AbCdEfGhIjKlMnOpQr-_testId123"
                onReset={vi.fn()}
            />,
        );

        expect(screen.queryByLabelText(/secret link qr code/i)).not.toBeInTheDocument();

        await user.click(screen.getByRole('button', {name: /show qr code/i}));

        await screen.findByText(/scan from another device/i);
        expect(await screen.findByLabelText(/secret link qr code/i)).toBeInTheDocument();
    });

    it('shows the audit link and live open log when sender notifications are enabled', async () => {
        fetch.mockImplementation(async (url) => {
            if (url === '/api/audit') {
                return {
                    ok: true,
                    json: async () => ({
                        status: 'ok',
                        kind: 'text',
                        createdAt: 1712671200,
                        expiresAt: 1712757600,
                        successfulReads: 2,
                        events: [
                            {
                                timestamp: 1712674800,
                                country: 'US',
                                network: 'Google LLC',
                                userAgent: 'Mozilla/5.0',
                                eventType: 'reveal_success',
                            },
                        ],
                    }),
                };
            }

            return {
                ok: true,
                json: async () => ({status: 'ok'}),
            };
        });

        render(
            <ShowNewLink
                newLink="http://localhost:3001/v/#AbCdEfGhIjKlMnOpQr-_testId123"
                auditLink="http://localhost:3001/a/#tZyXwVuTsRqPoNmLkJiHgtestId123"
                auditEnabled
                onReset={vi.fn()}
            />,
        );

        expect(await screen.findByLabelText(/audit link/i)).toBeInTheDocument();
        expect(await screen.findByText(/live open log/i)).toBeInTheDocument();
        expect(await screen.findByText('2')).toBeInTheDocument();
        expect(screen.getByText('US')).toBeInTheDocument();
        expect(screen.getByText('Google LLC')).toBeInTheDocument();
        expect(screen.queryByText(/5 opens/i)).not.toBeInTheDocument();
    });
});

describe('ViewSecretMessage component', () => {
    it('shows the pre-read state with decrypt button', () => {
        render(<ViewSecretMessage />);

        expect(screen.getByText(/encrypted message/i)).toBeInTheDocument();
        expect(screen.getByRole('button', {name: /decrypt & read/i})).toBeInTheDocument();
    });

    it('loads the QR UI on the view page only after the user requests it', async () => {
        const user = userEvent.setup();
        window.history.replaceState({keep: 'state'}, '', '/v/?keep=1#AbCdEfGhIjKlMnOpQr-_testId123');

        render(<ViewSecretMessage />);

        expect(location.hash).toBe('');
        expect(location.search).toBe('?keep=1');
        expect(history.state).toEqual({keep: 'state'});

        expect(screen.queryByLabelText(/secret link qr code/i)).not.toBeInTheDocument();

        await user.click(await screen.findByRole('button', {name: /show qr code/i}));

        await screen.findByText(/scan from another device/i);
        expect(await screen.findByLabelText(/secret link qr code/i)).toBeInTheDocument();
    });

    it('requires acknowledgement before opening when sender notifications are enabled', async () => {
        const user = userEvent.setup();
        const randomKey = 'A'.repeat(Constants.randomKeyLen);
        window.history.pushState({}, '', `/v/#${randomKey}testId123`);

        fetch.mockImplementation(async (url) => {
            if (url === '/api/info') {
                return {
                    ok: true,
                    json: async () => ({
                        status: 'ok',
                        auditEnabled: true,
                    }),
                };
            }

            return {
                ok: true,
                json: async () => ({status: 'ok'}),
            };
        });

        render(<ViewSecretMessage />);

        expect(await screen.findByText(/sender notification enabled/i)).toBeInTheDocument();

        const submitButton = screen.getByRole('button', {name: /open secret and notify sender/i});
        expect(submitButton).toBeDisabled();

        await user.click(screen.getByLabelText(/i understand the sender will be notified/i));

        expect(submitButton).toBeEnabled();
    });

    it('treats invalid view links as destroyed after submit', async () => {
        const user = userEvent.setup();

        render(<ViewSecretMessage />);

        await user.click(await screen.findByRole('button', {name: /decrypt & read/i}));

        expect(await screen.findByText(/already been read or has expired/i)).toBeInTheDocument();
        expect(fetch).not.toHaveBeenCalled();
    });
});

describe('crypto util', () => {
    it('round-trips HKDF-derived encryption and auth for a secret', async () => {
        const fullSecretKey = 'extra-passphraseAbCd1234';
        const {encryptedMessage, hashedKey} = await encryptSecretMessage('hello hkdf', fullSecretKey);

        await expect(hashSecretKey(fullSecretKey)).resolves.toBe(hashedKey);
        await expect(decryptSecretMessage(encryptedMessage, fullSecretKey)).resolves.toBe('hello hkdf');
    });

    it('generates 20-character url-safe random keys', () => {
        const randomKey = getRandomString(Constants.randomKeyLen);

        expect(Constants.randomKeyLen).toBe(20);
        expect(randomKey).toHaveLength(20);
        expect(randomKey).toMatch(/^[A-Za-z0-9_-]+$/);
    });
});
