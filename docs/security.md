# Security

## Report a problem

Please do not open a public issue for a security hole. Write to [destek@rootstation.com](mailto:destek@rootstation.com). Say which version you use and how to reproduce it.

## What you have to do

- Require two-factor sign-in, at least for administrators: panel → **Users → Two-factor sign-in**. Users who have not set it
  up yet can do nothing else in the panel until they have. API keys are not affected; delete those you do not need.
- Keep `.env`, `secrets/` and backups private. Whoever has them has everything.
- Leave port 8080 on `127.0.0.1` and open 8444 only between your own servers.
- Use TLS for encoders (port 443). On port 8000 the source password can be read on the way.
- Install updates of the software, Docker and the operating system.
- Give programs their own account and an API key that expires.

## How it is built

**Containers.** Engine, panel, media, archive and backup run as an unprivileged user with a read-only file system and
without Linux capabilities; the engine keeps only the one for ports below 1024. The images of engine, panel and archive
contain nothing but the program: no shell and no package manager. No container has access to Docker.
The databases are in a network without a way to the outside.

**Engine and panel** talk through a socket file on the server. From outside, the panel is reached only
through the engine and by HTTPS. The internal status port listens on `127.0.0.1`.

**Passwords.** Panel and source passwords are stored as Argon2id hashes. Source passwords are generated and
shown once. Wrong attempts are limited per address and account, also for encoders and the second factor. Known
combinations of address and account are not locked out by the attempts of others, also after a restart.

**Sessions** end after 12 hours without use and after 7 days at the latest. The cookie is not available to scripts and
not sent from other sites. Changing the password ends all other sessions and deletes the API keys of the account.

**Stored secrets**, such as the MaxMind key, are encrypted in the database with a key that lies outside it.

**Backups** are made by a container of their own that can read all data but accepts no connections. The web panel only
writes down what is wanted and hands out finished files. Each file is encrypted with your passphrase (age, scrypt and
ChaCha20-Poly1305). Passphrase and storage key are encrypted for this container, so the panel can set them but not read them.
Downloading, deleting and every change of the settings need the password again.

**Video** is handled in containers of its own. The one that takes the streams and the one that decodes them have no network at all. Streams to other
platforms leave through a third one, which connects to public addresses only. The stream keys of platforms and the passphrases for
SRT are encrypted in the database. For [WebRTC](video.md#webrtc) the server uses no outside servers (STUN or TURN), and the player
does not send it the addresses that viewers have in their own network. It sends a stream only to an address that has answered, so
that nobody can direct one at others, and takes no pictures, sound or data channels from viewers. Encoders that have not shown a key
yet, requests of one viewer at the same time and the amount of data that one viewer can fetch are limited.

**Input** from encoders and listeners is limited in size and time: request headers, titles, bit rate, connections
per address, waiting time. Uploaded files are converted by ffmpeg in a container without network access to the
outside. Audio must consist of valid frames of the announced format, with checksums where the format has them (Ogg, FLAC);
anything else is not passed on.

**Activity log.** Who did what and when, including every look at IP addresses and every export. Passwords
and keys are not written to it, nor to the logs of the containers.

**Between servers** every connection is encrypted with pinned certificates and has its own token.

**Player and station page.** Load nothing from other companies, set no cookies and have a strict content security policy. Texts and links of station owners are shown as text; links lead to web addresses only.

**Song covers.** The server, not the listener's browser, asks Deezer and then Apple's iTunes search for the cover of the song on air. It accepts pictures only from their two picture hosts over HTTPS, only JPEG, PNG and WebP up to 600 KB, and keeps at most 32 MB in memory. The switch is on the page "Public page" of the station.

## What it does not protect against

- Somebody with root rights on the server can read and change everything, including the 5651 archive before the
  timestamp of the day has been obtained.
- A large attack that fills your line has to be stopped by your provider.
- Listeners can record streams; there is no copy protection.
- No independent security audit has been made so far.
