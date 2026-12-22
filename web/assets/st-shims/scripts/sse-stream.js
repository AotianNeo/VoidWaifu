export function getEventSourceStream() {
    const decoder = new TextDecoder();
    let buffer = '',
        event = '',
        id = '',
        data = [];
    function parse(chunk, controller, final = false) {
        buffer += chunk;
        let end;
        while ((end = buffer.search(/[\r\n]/)) >= 0) {
            if (!final && end === buffer.length - 1 && buffer[end] === '\r') break;
            const line = buffer.slice(0, end);
            buffer = buffer.slice(end + (buffer.startsWith('\r\n', end) ? 2 : 1));
            if (!line) {
                if (data.length) controller.enqueue({ event: event || 'message', data: data.join('\n'), id });
                data = [];
                event = '';
                continue;
            }
            const colon = line.indexOf(':');
            const key = colon < 0 ? line : line.slice(0, colon);
            const value = colon < 0 ? '' : line.slice(colon + 1).replace(/^ /, '');
            if (key === 'data') data.push(value);
            if (key === 'event') event = value;
            if (key === 'id' && !value.includes('\0')) id = value;
        }
    }
    return new TransformStream({
        transform(chunk, controller) {
            parse(typeof chunk === 'string' ? chunk : decoder.decode(chunk, { stream: true }), controller);
        },
        flush(controller) {
            parse(decoder.decode(), controller, true);
        },
    });
}
