import React from 'react';
import {fireEvent, render, screen, waitFor} from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import {beforeEach, describe, expect, it, vi} from 'vitest';

const mockClipboardWriteText = vi.fn();

const fileProtocolMocks = vi.hoisted(() => ({
    encryptFile: vi.fn(),
    decryptFile: vi.fn(),
    downloadFile: vi.fn(),
}));

const fileApiMocks = vi.hoisted(() => ({
    saveFile: vi.fn(),
    getFile: vi.fn(),
    getFileInfo: vi.fn(),
    getAuditLog: vi.fn(),
}));

const protocolMocks = vi.hoisted(() => ({
    hashSecretKey: vi.fn(),
}));

vi.mock('../utils/fileProtocol', () => ({
    encryptFile: fileProtocolMocks.encryptFile,
    decryptFile: fileProtocolMocks.decryptFile,
    downloadFile: fileProtocolMocks.downloadFile,
}));

vi.mock('../utils/fileApi', () => ({
    saveFile: fileApiMocks.saveFile,
    getFile: fileApiMocks.getFile,
    getFileInfo: fileApiMocks.getFileInfo,
    getAuditLog: fileApiMocks.getAuditLog,
}));

vi.mock('../utils/protocol.mjs', async () => {
    const actual = await vi.importActual('../utils/protocol.mjs');
    return {
        ...actual,
        hashSecretKey: protocolMocks.hashSecretKey,
    };
});

import SecureFileShare from '../components/SecureFileShare';
import ViewSecretFile from '../components/ViewSecretFile';
import {Constants} from '../utils/util';

beforeEach(() => {
    vi.clearAllMocks();
    mockClipboardWriteText.mockResolvedValue(undefined);
    protocolMocks.hashSecretKey.mockResolvedValue('hashed-file-key');
    fileApiMocks.getFileInfo.mockResolvedValue({status: 'ok', auditEnabled: false});
    window.history.pushState({}, '', '/');
    window.scrollTo = vi.fn();
    Object.defineProperty(window.navigator, 'clipboard', {
        configurable: true,
        value: {
            writeText: mockClipboardWriteText,
        },
    });
});

describe('SecureFileShare component', () => {
    it('creates a file link from an encrypted upload', async () => {
        const user = userEvent.setup();
        const file = new File(['hello world'], 'secret.txt', {type: 'text/plain'});
        const randomKey = 'R'.repeat(Constants.randomKeyLen);

        fileProtocolMocks.encryptFile.mockResolvedValue({
            encryptedBlob: new Blob(['encrypted-bytes']),
            hashedKey: 'hashed-upload-key',
            randomKey,
        });
        fileApiMocks.saveFile.mockImplementation(async (_blob, _hashedKey, _duration, _options, onProgress) => {
            onProgress(0.55);
            return {
                status: 'ok',
                newId: 'file123',
            };
        });

        const {container} = render(<SecureFileShare />);
        const fileInput = container.querySelector('input[type="file"]');

        fireEvent.change(fileInput, {target: {files: [file]}});
        await user.click(screen.getByRole('button', {name: /create file link/i}));

        await waitFor(() => {
            expect(fileProtocolMocks.encryptFile).toHaveBeenCalledWith(file, '');
        });

        expect(fileApiMocks.saveFile).toHaveBeenCalledWith(
            expect.any(Blob),
            'hashed-upload-key',
            Constants.defaultDuration,
            {
                auditEnabled: false,
                auditHashedKey: '',
                maxViews: 1,
            },
            expect.any(Function),
        );

        const linkInput = await screen.findByLabelText(/secret one-time link/i);
        expect(linkInput.value).toContain('/f/#');
        expect(linkInput.value).toContain(randomKey);
        expect(linkInput.value).toContain('file123');
    });

    it('rejects oversized files before encryption or upload', () => {
        const largeFile = new File(
            [new Uint8Array(Constants.maxFileSizeBytes + 1)],
            'too-large.bin',
            {type: 'application/octet-stream'},
        );

        const {container} = render(<SecureFileShare />);
        const fileInput = container.querySelector('input[type="file"]');

        fireEvent.change(fileInput, {target: {files: [largeFile]}});

        expect(screen.getByText(/file is too large/i)).toBeInTheDocument();
        expect(screen.getByRole('button', {name: /create file link/i})).toBeDisabled();
        expect(fileProtocolMocks.encryptFile).not.toHaveBeenCalled();
        expect(fileApiMocks.saveFile).not.toHaveBeenCalled();
    });
});

describe('ViewSecretFile component', () => {
    it('asks for a passphrase after a wrong-key response', async () => {
        const user = userEvent.setup();
        const randomKey = 'A'.repeat(Constants.randomKeyLen);
        window.history.replaceState({keep: 'state'}, '', `/f/?keep=1#${randomKey}file123`);
        fileApiMocks.getFile.mockResolvedValue({status: 'wrong key'});

        render(<ViewSecretFile />);

        expect(location.hash).toBe('');
        expect(location.search).toBe('?keep=1');
        expect(history.state).toEqual({keep: 'state'});

        await user.click(screen.getByRole('button', {name: /download the file/i}));

        expect(await screen.findByText(/wrong passphrase/i)).toBeInTheDocument();
        expect(screen.getByLabelText(/passphrase required/i)).toHaveAttribute('type', 'password');

        expect(protocolMocks.hashSecretKey).toHaveBeenCalledWith(randomKey);
        expect(fileApiMocks.getFile).toHaveBeenCalledWith('file123', 'hashed-file-key');
        expect(fileApiMocks.getFileInfo).toHaveBeenCalledWith('file123');
    });

    it('downloads and destroys the file after successful decryption', async () => {
        const user = userEvent.setup();
        const randomKey = 'B'.repeat(Constants.randomKeyLen);
        const meta = {
            name: 'secret.txt',
            type: 'text/plain',
            size: 3,
        };
        const fileBytes = new Uint8Array([4, 5, 6]);

        window.history.pushState({}, '', `/f/#${randomKey}file123`);
        fileApiMocks.getFile.mockResolvedValue({
            status: 'ok',
            data: new Uint8Array([1, 2, 3]),
        });
        fileProtocolMocks.decryptFile.mockResolvedValue({meta, fileBytes});

        render(<ViewSecretFile />);

        await user.click(screen.getByRole('button', {name: /download the file/i}));

        await waitFor(() => {
            expect(fileProtocolMocks.downloadFile).toHaveBeenCalledWith(meta, fileBytes);
        });

        expect(await screen.findByText(/file downloaded successfully/i)).toBeInTheDocument();
        expect(fileApiMocks.getFile).toHaveBeenCalledWith('file123', 'hashed-file-key');
    });

    it('requires acknowledgement before download when sender notifications are enabled', async () => {
        const user = userEvent.setup();
        const randomKey = 'C'.repeat(Constants.randomKeyLen);
        window.history.pushState({}, '', `/f/#${randomKey}file123`);
        fileApiMocks.getFileInfo.mockResolvedValue({status: 'ok', auditEnabled: true});

        render(<ViewSecretFile />);

        expect(await screen.findByText(/sender notification enabled/i)).toBeInTheDocument();

        const submitButton = screen.getByRole('button', {name: /download file and notify sender/i});
        expect(submitButton).toBeDisabled();

        await user.click(screen.getByLabelText(/i understand the sender will be notified/i));

        expect(submitButton).toBeEnabled();
    });
});
