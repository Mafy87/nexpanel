# Announcement Cards, Renewal Cards and the status cards (beta)

Both show a picture over the live channel for a few seconds, then the channel comes back live. The picture is
drawn by the streaming server from text (Go fonts, accents included): there is no FFmpeg and no transcoding of
the channel. The picture is encoded once per card and channel size, then only the video packets of the viewers
concerned are swapped; the sound goes on. MPEG-TS and HLS (also the HLS of DASH channels). H.264 channels only.

## Where the cards run

With load balancers, the cards never use the main server: the pictures (page previews, sent cards) are drawn by
an online load balancer (the least busy one), and each load balancer makes and plays the cards of its own viewers.
A server without viewers (the main of a cluster) makes and keeps no card. The main only sends the card's text to the
servers concerned. A panel without load balancer does everything on its single server.

## Announcement Cards

Top bar > **Cards** (admin, permission "Announcement Cards").

1. Write a title and a message, choose a style (Night, Notice, Light) and the seconds on screen (5 to 60).
2. Choose who gets it: chosen lines (every device of the line), the clients of chosen resellers (their
   sub-resellers included) or everyone; only live channels, or some channels / categories.
3. **Who gets it now** counts the viewers watching now (only current viewers get a card), **Send card** sends it.

MAG boxes watching a film or a series get the text as a box message ("MAG boxes on films / series"). Other apps
playing a film or a series are not reached: a server cannot pause and resume them.

**Exclusions**: apps by user agent (part of the name, any case) and restreamer lines are left out when you send to
everyone or to the clients of a reseller. Lines chosen by name always get it.

**Sent cards** keeps the last 5, with their picture and **Status** (shown, back to the channel, not possible and
why). A card's picture leaves the streaming servers once its viewers had their time; older cards leave the database.

## Renewal Cards

Settings > Status videos > **Subscription expiring soon** shows the server's message once a day, during the last
days of a subscription (MPEG-TS). With a renewal card, the clients concerned get that card over their channel
instead (MPEG-TS and HLS), with the same days and once a day per line. Trials and restreamer lines never get it.

The card comes 3 seconds after the channel's picture appears on the viewer's screen (the prebuffer counted), and
counts as seen once the viewer still watches a few seconds after it began: a viewer who zaps before, or who is on a
channel that cannot show it (not H.264), gets it on his next channel.

Renewal cards are **off by default** (beta), also after an update: Cards > Renewal cards > **Renewal cards are
on / off** turns them on or off on every server. While they are off, no card is shown (the admin's included), every
client gets the server's message, the resellers see their Renewal Card tab greyed with a message, and the streaming
servers keep no card in memory. The cards already written are kept for when the feature is turned on again.

- **Resellers**: My Account > **Renewal Card**. A sub-reseller without his own card leaves his clients the server's message.
- **Admin**: My Account > **Renewal Card**, for the clients without a reseller (shown as soon as it is saved).

The card holds what its owner writes: title, message, style, seconds on screen, a logo (PNG or JPG, 1 MB at most),
up to 8 contacts (website, phone, WhatsApp, Telegram, Facebook, Messenger, Instagram, TikTok, email or anything
else) with the name shown for each, a QR code to one contact, and the days left in English, French, Spanish,
Portuguese or German (or not shown). The page shows the card as the streaming server draws it.

### Approval

Cards > Renewal cards > **Approve each change of a reseller's card** (on by default):

- each change of a reseller's card waits for the admin; meanwhile his clients see his last approved card, or the
  server's message if none was approved yet;
- the top bar shows how many cards wait; the admin sees the card shown now and the one waiting;
- **Approve**, or **Reject** with a reason the reseller reads on his page until his next change;
- the admin can turn any reseller's card off (his clients get the server's message);
- turning approval off shows the changes waiting at once.

### Made ahead

When a card is published, every streaming server makes it for each day left (for example 7 days to 1 day) in
full HD and HD, and in the other sizes its channels showed cards in during the week: a viewer gets a picture
already made. About 1.7 MB of memory and 2 seconds of one core per card on each server, once; a card turned off or
changed leaves the memory.

## Measured

Test servers (16 cores), one 720p H.264 channel at 1.5 Mb/s, 100 viewers at the same time, 40 seconds, card 15 s
(checked in recorded viewers: channel, card, channel again):

| 100 viewers | CPU average / peak | Memory | Data per viewer |
|---|---|---|---|
| Regular channel, MPEG-TS | 0.05 / 0.11 core | +12 MB | 2.06 Mb/s |
| Renewal card, MPEG-TS | 0.05 / 0.11 core | +31 MB | 2.27 Mb/s |
| Announcement card, MPEG-TS | 0.05 / 0.19 core | +3 MB | 1.99 Mb/s |
| Regular channel, HLS | 0.03 / 0.13 core | +1 MB | 2.21 Mb/s |
| Renewal card, HLS | 0.05 / 0.18 core | +196 MB at the peak, freed after | 2.88 Mb/s |
| Announcement card, HLS | 0.05 / 0.23 core | +177 MB at the peak, freed after | 2.61 Mb/s |

- A card costs about the same CPU as the channel itself: nothing is transcoded, the pictures are made ahead.
- HLS needs about 2 MB of memory per viewer during the card (each viewer's card segments), given back after it.
- A renewal card made ahead: about 2 seconds of one core and 1.7 MB of memory per card, once, on each load balancer
  with viewers.
- An announcement picture: drawn in a few milliseconds, encoded once per channel size (0.07 s for 720p, 0.16 s for
  1080p of one core).

## Status cards

Settings > Status videos: each status (**Channel offline**, **Line disabled or banned**, **Subscription expired**,
**Subscription expiring soon**, **Too many connections**) shows a **Card** or a **Video**. A card is a title, a
message and a style (Night, Notice, Light) with a preview. Like the video, it is the same card for everybody, made once
ahead (again when its text changes) on the servers with viewers, and shown exactly where the video is.

A new installation starts with the cards and these words, which the admin can change:

| Status | Title | Message |
|---|---|---|
| Channel offline | This channel is unavailable right now | It will be back soon. Try another channel or come back in a few minutes. |
| Line disabled or banned | This account is disabled | Contact your provider to get your access back. |
| Subscription expired | Your subscription has expired | Contact your provider to renew it and watch again. |
| Subscription expiring soon | Your subscription ends soon | Contact your provider to renew it and keep watching without a break. |
| Too many connections | This account is already in use | This subscription is already playing on another device. Stop it there, then try again. |

An update keeps the videos: the cards are ready with these words, the admin switches a status to **Card** when he
wants (the Too many connections card of 1.6.2 stays as he wrote it). The switch at the left of a status still turns
it off: the viewer then gets the error without a card or a video.

### Too many connections

Like XC VM's "connected" video, the card or video goes to the place refused by **One IP per line at a time**
(Settings > Security) or when the line has no connection left.

A line full of connections works as in XC VM: a new device closes the oldest connection of the line at once, even at
the same address (each app or device counts: line + address + app, and each MPEG-TS stream). With the card chosen, the
device closed for another one first sees the card on its own picture for 10 seconds (MPEG-TS and HLS, H.264 channels),
then its connection closes, so a player that does not reconnect stays on the card. Coming back, it is a new connection
and wins, as in XC VM. The same device changing channel and restreamer lines are closed at once.

The card is a 10 s picture with silent sound, played like the video (MPEG-TS loop, HLS, once for a film). With load
balancers, the main server sends the refused viewer to an online load balancer (a signed address, valid 15 min) that
plays the video or the card; with no load balancer online, the viewer is refused without them.

