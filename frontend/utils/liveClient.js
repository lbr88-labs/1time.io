export function openLiveSocket(role, {onOpen, onMessage, onDisconnect}, roomId) {
  const url = new URL('/api/live/ws', window.location.origin);
  url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:';
  url.searchParams.set('role', role);
  if (roomId) url.searchParams.set('room', roomId);

  const socket = new WebSocket(url);
  if (onOpen) socket.addEventListener('open', onOpen);
  socket.addEventListener('message', event => {
    let message;
    try {
      message = JSON.parse(event.data);
    } catch {
      onDisconnect();
      return;
    }
    onMessage(message);
  });
  socket.addEventListener('close', onDisconnect);
  socket.addEventListener('error', onDisconnect);
  return socket;
}

export function sendLiveMessage(socket, message) {
  if (socket.readyState !== WebSocket.OPEN) return false;
  socket.send(JSON.stringify(message));
  return true;
}

export function liveErrorMessage(code) {
  switch (code) {
    case 'not_found': return 'This live share was not found. Ask the sender for a new link.';
    case 'busy': return 'This live share is busy with another reader.';
    case 'bad_request': return 'The server rejected the live share request.';
    case 'capacity': return 'The live share limit was reached. Try again after another live share closes.';
    default: return 'The live share could not be completed.';
  }
}
