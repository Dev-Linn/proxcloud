# The sign-in drill's mail server (test/sso-drill/run.sh): takes every message without TLS or a login and writes it to
# /drill/mail/<number>.eml. Standard library only.
import socketserver


class Session(socketserver.StreamRequestHandler):
    def reply(self, line):
        self.wfile.write(line.encode() + b"\r\n")

    def handle(self):
        self.reply("220 fake smtp")
        for line in self.rfile:
            verb = line.strip().upper()
            if verb == b"DATA":
                self.reply("354 go on")
                message = b""
                for part in self.rfile:
                    if part == b".\r\n":
                        break
                    message += part
                self.server.count += 1
                with open("/drill/mail/%d.eml" % self.server.count, "wb") as out:
                    out.write(message)
            elif verb == b"QUIT":
                self.reply("221 bye")
                return
            if verb:
                self.reply("250 ok")


socketserver.ThreadingTCPServer.allow_reuse_address = True
server = socketserver.ThreadingTCPServer(("0.0.0.0", 25), Session)
server.count = 0
print("fake smtp ready", flush=True)
server.serve_forever()
