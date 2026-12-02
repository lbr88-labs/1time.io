import {StrictMode} from 'react';
import {act, cleanup, render, screen, within} from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import {afterEach, beforeEach, expect, it, vi} from 'vitest';
import App from './App';
import LiveShareSender from '../components/LiveShareSender';

const roomId = '0123456789abcdef0123456789abcdef';
const readerInfo = {ip: '203.0.113.8', network: 'Example ISP', country: 'DK', userAgent: 'Example Browser'};
const verificationCode = /^[A-Z][a-z]+(?:-[A-Z][a-z]+){3}$/;
const plaintext = 'the secret 🔐';

function relay() {
  let room;
  const shutdown = () => {
    const {sender, reader} = room;
    room = undefined;
    const message = {type: 'closed', reason: 'shutdown'};
    sender.finish(message);
    reader.finish(message);
  };
  return class RelaySocket extends EventTarget {
    static OPEN = 1;
    static shutdown = shutdown;
    readyState = 0;

    constructor(uri) {
      super();
      const url = new URL(uri);
      if (url.pathname !== '/api/live/ws' || url.origin !== window.location.origin.replace(/^http/, 'ws') || url.hash) {
        throw new Error('Wrong WebSocket endpoint');
      }
      this.role = url.searchParams.get('role');
      queueMicrotask(() => {
        if (this.readyState !== 0) return;
        this.readyState = RelaySocket.OPEN;
        this.dispatchEvent(new Event('open'));
        if (this.role === 'sender') {
          room = {sender: this};
          this.emit({type: 'room', room: roomId, expiresAt: Math.floor(Date.now() / 1000) + 3600});
        } else if (this.role !== 'reader' || !room || url.searchParams.get('room') !== roomId) {
          this.finish({type: 'error', code: 'not_found'});
        } else if (room.reader || room.released) {
          this.finish({type: 'error', code: 'busy'});
        } else {
          room.reader = this;
        }
      });
    }

    emit(message) {
      this.dispatchEvent(new MessageEvent('message', {data: JSON.stringify(message)}));
    }

    finish(message) {
      this.emit(message);
      this.readyState = 3;
      this.dispatchEvent(new Event('close'));
    }

    send(data) {
      const message = JSON.parse(data);
      queueMicrotask(() => {
        if (!room || this.readyState !== RelaySocket.OPEN) return;
        const {sender, reader} = room;
        if (this === reader && message.type === 'hello' && !room.readerHello) {
          room.readerHello = true;
          sender.emit({type: 'reader', pub: message.pub, info: readerInfo});
        } else if (this === sender && message.type === 'hello' && room.readerHello && !room.senderHello) {
          room.senderHello = true;
          reader.emit({type: 'hello', pub: message.pub});
        } else if (this === reader && message.type === 'confirm' && room.senderHello && !room.confirmed) {
          room.confirmed = true;
          sender.emit({type: 'confirm', mac: message.mac});
        } else if (this === sender && message.type === 'release' && room.confirmed && !room.released) {
          room.released = true;
          reader.emit({type: 'secret', payload: message.payload});
        } else if (this === sender && message.type === 'deny' && room.readerHello && !room.released) {
          room = {sender};
          reader.finish({type: 'denied'});
        } else if (this === reader && message.type === 'received' && room.released) {
          room = undefined;
          sender.emit({type: 'delivered'});
          sender.finish({type: 'closed', reason: 'delivered'});
          reader.finish({type: 'closed', reason: 'delivered'});
        } else {
          this.finish({type: 'error', code: 'bad_request'});
        }
      });
    }

    close() {
      if (this.readyState === 3) return;
      this.readyState = 3;
      queueMicrotask(() => {
        this.dispatchEvent(new Event('close'));
        if (room?.sender === this) {
          const {reader} = room;
          room = undefined;
          reader?.finish({type: 'closed', reason: 'sender_left'});
        } else if (room?.reader === this) {
          const {sender, released} = room;
          room = released ? undefined : {sender};
          if (released) sender.finish({type: 'closed', reason: 'reader_left'});
          else sender.emit({type: 'reader_left'});
        }
      });
    }
  };
}

beforeEach(() => {
  window.history.replaceState({}, '', '/');
  window.sessionStorage.clear();
  vi.stubGlobal('WebSocket', relay());
});

afterEach(() => {
  cleanup();
  vi.unstubAllGlobals();
  window.history.replaceState({}, '', '/');
});

async function startShare() {
  const user = userEvent.setup();
  const sender = within(render(<LiveShareSender />).container);
  await user.type(sender.getByRole('textbox', {name: /your secret/i}), plaintext);
  await user.click(sender.getByRole('button', {name: /start live share/i}));
  const link = new URL((await sender.findByRole('textbox', {name: /live share link/i})).value);
  return {sender, user, link};
}

function openReader(link) {
  window.history.replaceState({keep: 'state'}, '', `${link.pathname}${link.search}${link.hash}`);
  const reader = within(render(<StrictMode><App /></StrictMode>).container);
  expect(window.location.hash).toBe('');
  expect(window.history.state).toEqual({keep: 'state'});
  expect(document.title).toMatch(/^Live Share \| /);
  return reader;
}

it('persists Live Share as a home mode without changing the route', async () => {
  const user = userEvent.setup();
  const app = render(<App />);
  await user.click(screen.getByRole('button', {name: 'Live Share'}));
  expect(await screen.findByRole('textbox', {name: /your secret/i})).toBeInTheDocument();
  expect(document.title).toMatch(/^Live Share \| /);
  expect(window.location.pathname).toBe('/');
  app.unmount();
  render(<App />);
  expect(screen.getByRole('button', {name: 'Live Share'})).toHaveAttribute('aria-pressed', 'true');
});

it('lets both people compare the code and delivers the secret after approval', async () => {
  const {sender, user, link} = await startShare();
  expect(window.dispatchEvent(new Event('beforeunload', {cancelable: true}))).toBe(false);
  const reader = openReader(link);
  const code = (await reader.findByText(verificationCode)).textContent;
  expect(await sender.findByText(code)).toBeInTheDocument();
  expect(await sender.findByText('Link verified')).toBeInTheDocument();
  for (const detail of Object.values(readerInfo)) expect(sender.getByText(detail)).toBeInTheDocument();
  expect(reader.queryByText(plaintext)).not.toBeInTheDocument();

  await user.click(sender.getByRole('button', {name: 'Release'}));
  expect(await reader.findByText(plaintext)).toBeInTheDocument();
  expect(await sender.findByText('Delivered')).toBeInTheDocument();
  expect(window.dispatchEvent(new Event('beforeunload', {cancelable: true}))).toBe(true);
  expect(sender.getByText(readerInfo.ip)).toBeInTheDocument();
  await user.click(sender.getByRole('button', {name: /start a new live share/i}));
  expect(sender.getByRole('textbox', {name: /your secret/i})).toHaveValue('');
});

it('denies a reader without releasing the secret and lets another reader join', async () => {
  const {sender, user, link} = await startShare();
  const denied = openReader(link);
  expect(await sender.findByText('Link verified')).toBeInTheDocument();
  await user.click(sender.getByRole('button', {name: 'Deny'}));
  expect(await denied.findByText(/sender denied/i)).toBeInTheDocument();
  expect(denied.queryByText(plaintext)).not.toBeInTheDocument();

  const next = openReader(link);
  await next.findByText(verificationCode);
  expect(await sender.findByText('Link verified')).toBeInTheDocument();
  await user.click(sender.getByRole('button', {name: 'Release'}));
  expect(await next.findByText(plaintext)).toBeInTheDocument();
});

it('keeps Release disabled when the reader has a different fragment key', async () => {
  const {sender, link} = await startShare();
  const replacement = link.hash[1] === 'A' ? 'B' : 'A';
  link.hash = `#${replacement}${link.hash.slice(2)}`;
  const reader = openReader(link);
  expect(await reader.findByText(verificationCode)).toBeInTheDocument();
  expect(await sender.findByText('Link check failed: do not release')).toBeInTheDocument();
  expect(sender.getByRole('button', {name: 'Release'})).toBeDisabled();
});

it('tells both parties how to recover when the relay shuts down', async () => {
  const {sender, link} = await startShare();
  const reader = openReader(link);
  await reader.findByText(/waiting for the sender to approve/i);

  act(() => WebSocket.shutdown());

  expect(reader.getByRole('alert')).toHaveTextContent('The server restarted. Ask the sender for a new link.');
  expect(sender.getByRole('alert')).toHaveTextContent('The server restarted. Start a new live share.');
  expect(sender.queryByLabelText('Live share link')).not.toBeInTheDocument();
});
