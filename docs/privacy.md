# Personal data

This page describes what the software stores, so that you can write your own documents. The
default times are suggestions; you can change them in the panel.

## What is stored

| Data | Purpose | Kept for | Then |
|---|---|---|---|
| Access log: full IP address and port, time, address requested, amount of data, result | Attacks and abuse | 7 days | Deleted |
| Listening session: country, city, provider (ASN), kind of player and device, duration, amount of data | Statistics | 90 days | Turned into daily totals and deleted |
| Daily totals | Long-term reports | Unlimited | Values with fewer than 10 sessions are counted under "Diğer" (others) |
| Numbers of listeners per minute, without any detail | Charts | 2 years | Deleted |
| Songs with numbers of listeners | Reports | Unlimited | – |
| Keyed hash of address and account after a correct password, for the panel and encoders | Not locking them out during an attack | 30 days | Deleted |
| Accounts of the panel: e-mail address, name, password hash | Signing in | Until deleted | Deleted |
| Activity log of the panel | Accountability | 1 year | Deleted |
| 5651 archive, only if switched on | Legal obligation in Turkey | 1 to 2 years | Deleted |

Change the times in the panel under **Settings → Retention**. A reason is required and recorded.
Deletion runs every day by itself; the result is shown under **System**.

What is not stored:

- An IP address in the statistics, not even a shortened one. Country and provider are looked up on your server
  when the listener connects. Nothing is sent to MaxMind.
- Cookies or identifiers of listeners. HLS uses a random session number in the address of the stream, which
  ends with the session.

Keep in mind:

- The built-in home page at `/` of the stream domain loads its style sheet from cdn.jsdelivr.net, so the browsers of its
  visitors connect to that service. Listeners and the player do not. Replace the page under **Settings → Home page** to avoid it.
- The smallest group counts **sessions, not persons**. One listener who connects ten times makes a group of ten.
  Raise the number if your stations are small.
- Uncommon combinations of city, provider and time can point to a person during the 90 days. Station owners see
  a listener's country, approximate city, provider and player while they are connected, but no IP address.
- City data of GeoLite is only approximate.
- The map of the world is drawn by the panel itself; no map service is contacted. Its outlines follow the country codes of
  the databases and are no statement about borders. The figures for a period keep the smallest group; **Listening now** counts
  the connected listeners, whom the list of listeners shows one by one anyway.
- The standard logs of the containers contain technical messages. They are limited to 30 MB for each container.
- A public station page shows the current song and the last songs, and the number of listeners unless you hide it. Nothing about single listeners.
- For such a page your server sends artist and title of the current song to Deezer and, if nothing is found there, to
  Apple's iTunes search. They see the address of your server, never that of a listener. Switch it off under **Public
  page → Show covers of the songs**. Whether you may show the covers depends on the terms of these services.
- When a video station sends to other platforms, these get the stream and the address of your server, but nothing about viewers.
- Backups contain the sessions and totals, but not the access log. Do not keep them longer than the data itself.

## Who sees what

| | Administrator | Station owner |
|---|---|---|
| Full IP addresses | Yes, every look is recorded | No |
| Country, city, provider, player of connected listeners | Yes | Own stations |
| Reports | All | Own stations |
| 5651 archive | With second factor and reason, recorded | No |

## Requests by a person

A listener can ask what you know about them, or ask you to delete it. The only data that can be assigned to them is
found by IP address and time: panel → **Addresses and blocks → Access log**. There you can save the records as a file or
delete them. Statistics cannot be assigned to a person any more. The 5651 archive is not changed before its
legal period ends.

## Templates

Fill in the parts in square brackets.

- Privacy notice for listeners: [English](templates/privacy-notice.en.md), [Türkçe](templates/aydinlatma-metni.tr.md)
- Data processing agreement between hosting company and station: [English](templates/data-processing-agreement.en.md), [Türkçe](templates/veri-isleme-sozlesmesi.tr.md)
- Record of processing activities: [English](templates/processing-record.en.md), [Türkçe](templates/isleme-envanteri.tr.md)

Who is controller and who is processor depends on your contracts. Often the station decides why
listeners' data is processed, and the hosting company processes it on its behalf. For the access log and the 5651 archive
the hosting company usually has reasons of its own.
