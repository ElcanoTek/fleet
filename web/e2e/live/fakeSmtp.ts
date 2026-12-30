import net from "node:net";

// A mail server that keeps what it is sent: enough SMTP for fleet's notifier
// (EHLO, MAIL, RCPT, DATA, QUIT; no TLS, no sign-in).

export type Mail = { to: string[]; data: string };

export async function startFakeSmtp(): Promise<{ port: number; mails: Mail[]; close: () => Promise<void> }> {
  const mails: Mail[] = [];
  const sockets = new Set<net.Socket>();
  const server = net.createServer((socket) => {
    sockets.add(socket);
    socket.on("close", () => sockets.delete(socket));
    socket.on("error", () => socket.destroy());
    let buffer = "";
    let inData = false;
    let to: string[] = [];
    const reply = (line: string) => socket.write(`${line}\r\n`);
    reply("220 fake ESMTP");
    socket.on("data", (chunk) => {
      buffer += chunk.toString("utf8");
      for (;;) {
        const end = inData ? buffer.indexOf("\r\n.\r\n") : buffer.indexOf("\r\n");
        if (end < 0) return;
        const text = buffer.slice(0, end);
        buffer = buffer.slice(end + (inData ? 5 : 2));
        if (inData) {
          inData = false;
          mails.push({ to, data: text });
          to = [];
          reply("250 kept");
        } else if (/^DATA/i.test(text)) {
          inData = true;
          reply("354 go on");
        } else if (/^RCPT TO:/i.test(text)) {
          to.push(text.replace(/^RCPT TO:\s*<?([^>]*)>?.*$/i, "$1"));
          reply("250 ok");
        } else if (/^QUIT/i.test(text)) {
          reply("221 bye");
          socket.end();
        } else {
          reply("250 ok");
        }
      }
    });
  });
  await new Promise<void>((ok, bad) => server.once("error", bad).listen(0, "127.0.0.1", ok));
  return {
    port: (server.address() as net.AddressInfo).port,
    mails,
    close: () =>
      new Promise((ok) => {
        for (const s of sockets) s.destroy();
        server.close(() => ok());
      }),
  };
}
