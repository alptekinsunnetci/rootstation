# Data processing agreement

> Template for the case that the station is the controller and the hosting company the processor. Decide the roles
> according to your own contracts. Under the GDPR see Article 28.

**Controller:** [STATION], [ADDRESS]
**Processor:** [HOSTING COMPANY], [ADDRESS]
**Date:** [ ]

## 1. Subject and duration

The processor delivers the controller's radio stream to listeners and produces listening statistics. This agreement
applies as long as [SERVICE CONTRACT] is in force.

## 2. Data

| | |
|---|---|
| Persons concerned | Listeners, users of the panel at the station |
| Kinds of data | IP address and port, time of connection, address requested, amount of data; country, approximate city, internet provider, kind of player and device, duration; e-mail address and name of panel users |
| Purpose | Delivery of the stream, statistics, security |
| Duration | Full IP address [7] days, sessions [90] days, activity log [365] days |

[Records under Turkish law no. 5651 are kept by the processor as a separate controller, for its own legal obligation.]

## 3. Duties of the processor

The processor

1. processes the data only on documented instructions of the controller,
2. binds everybody who has access to confidentiality,
3. applies the security measures of annex 1,
4. does not use a sub-processor that is not in annex 2 without informing the controller [30] days before, so that the controller can object, and passes on the same duties to it,
5. helps the controller to answer requests by the persons concerned, and with impact assessments,
6. reports a personal data breach without undue delay, at the latest [48] hours after becoming aware of it,
7. deletes or returns the data within [30] days after the end of the contract, unless the law requires storage,
8. provides the information needed to show that it fulfils these duties and allows audits.

## Annex 1: Security measures

- Passwords are stored as hashes, the panel has two-factor sign-in, wrong attempts are limited.
- Only the server administrator sees full IP addresses, and every look is recorded. The statistics contain no IP addresses.
- The panel is available only by HTTPS. Connections between servers are encrypted.
- Data is deleted automatically every day when its time has ended.
- [Backup: how often, encryption, place, duration]
- [Measures of the data centre]
- [Updates]

## Annex 2: Sub-processors

| Company | Task | Place |
|---|---|---|
| [DATA CENTRE] | Server | [COUNTRY] |
| [ ] | | |

[SIGNATURES]
