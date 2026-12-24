/**
 * This file is part of All-Chat.
 * Copyright (C) 2026 caesarakalaeii
 *
 * This program is free software: you can redistribute it and/or modify
 * it under the terms of the GNU Affero General Public License as published by
 * the Free Software Foundation, either version 3 of the License, or
 * (at your option) any later version.
 *
 * This program is distributed in the hope that it will be useful,
 * but WITHOUT ANY WARRANTY; without even the implied warranty of
 * MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
 * GNU Affero General Public License for more details.
 *
 * You should have received a copy of the GNU Affero General Public License
 * along with this program. If not, see <https://www.gnu.org/licenses/>.
 */

/**
 * Bodies of /llms.txt and /llms-full.txt (llmstxt.org format).
 *
 * Machine-facing English, not UI copy, so it lives here rather than in the
 * i18n catalog. Where the catalog already holds the exact answer (the landing
 * FAQ), it is read from there so the two cannot drift apart.
 */

import { VS_TOOLS } from '@/components/guides/compareData'
import { POSTS } from '@/content/blog'
import {
  DISCORD_INVITE_URL,
  EXTENSION_CHROME_URL,
  EXTENSION_FIREFOX_URL,
  PATREON_PAGE_URL,
} from '@/lib/constants'
import { FAQ_MESSAGE_STEMS } from '@/lib/faq'
import { getTranslations } from '@/lib/i18n'

const SITE_URL = 'https://allch.at'
const REPO_URL = 'https://github.com/caesarakalaeii/all-chat'

const OVERLAY_URL = `${SITE_URL}/overlay/<overlay-id>`
const MONITOR_URL = `${OVERLAY_URL}/view`
const DOCK_URL = `${MONITOR_URL}?dock=1`

const HEADER = `# All-Chat

> All-Chat is a free, open-source (AGPL-3.0) chat overlay for OBS. It merges live chat from Twitch, YouTube, Kick, TikTok and Discord into one feed, with 7TV, BTTV and FFZ emotes. Alert overlays, a chat bot with chat commands and timers, text-to-speech, polls and moderation are built in. It runs in the browser, so there is nothing to install. The hosted service runs at ${SITE_URL}; the source code is on GitHub.`

function overview(): string {
  return `Sign in at ${SITE_URL} with a Twitch, YouTube or Kick account, create an overlay, add the chat sources you want, and paste the overlay URL into an OBS Browser Source. One account can have several overlays, each with its own mix of chat sources and its own theme.

- OBS overlay: ${OVERLAY_URL}, added to OBS as a Browser Source. The background is transparent.
- Chat monitor: ${MONITOR_URL}, a readable view of the same chat for the streamer, with an activity feed beside it. Sending messages, moderation, polls and predictions are run from here. It requires signing in.
- OBS dock: ${DOCK_URL}, the chat monitor laid out for a narrow OBS panel, added under View > Docks > Custom Browser Docks. Streamlabs custom browser docks take the same URL.
- Emotes: 7TV, BTTV and FFZ, plus native Twitch and YouTube emotes.
- Look: 16 built-in themes, or your own CSS.
- Alert overlays: an overlay of kind Alerts is an alert box in its own Browser Source. Subs, bits, raids, follows, Super Chats, memberships and TikTok gifts pop up one at a time with text, an image or GIF and a sound. Each event type can have its own look, or custom HTML, CSS and JavaScript.
- Chat bot: chat commands (!commands), keyword triggers and timers, defined once and active in every merged chat. Replies are templates with variables, web lookups and sandboxed JavaScript, sent by the All-Chat Bot or your own account. A command can also clip the live Twitch stream or show its own alert on the alerts overlay.
- Text-to-speech: chat read aloud with browser voices, or with ElevenLabs voices on premium.
- Engagement: cross-platform polls, predictions and per-overlay viewer points, an events feed (subs, bits, raids, Super Chats, memberships, follows) and an end-of-stream credit roll.
- Browser extension for Chrome and Firefox that replaces native Twitch, YouTube and Kick chat with the All-Chat feed on channels whose streamer uses All-Chat, described at ${SITE_URL}/browser-extension.
- Developer API: a public WebSocket stream of the normalized chat, documented at ${SITE_URL}/docs/api.
- Demand-driven: a platform is read only while an overlay that uses it is connected. With "Shutdown source when not visible" ticked in OBS, hiding the source stops the reading after a grace period.
- Privacy: no cookies and no viewer tracking. Usage analytics are cookieless and self-hosted, and chat messages are deleted after about an hour.`
}

const PLATFORMS = `- Twitch: read through Twitch EventSub.
- YouTube: read through the YouTube Data API or through an InnerTube poller that uses no API quota.
- Kick: read through Kick's realtime WebSocket (Centrifugo or Pusher, whichever Kick serves).
- TikTok: TikTok has no public API for LIVE chat. Every tool that shows TikTok LIVE chat, All-Chat included, reads it the way TikTok's own web player does. All-Chat signs those connections with its own open-source signing service (${REPO_URL}/tree/main/services/tiktok-signer); no third-party sign server is involved. When TikTok started requiring browser-grade sessions on 2026-09-09, All-Chat adapted within a week. For premium streamers, a second delivery path takes over when TikTok refuses the primary connection.
- Discord: the All-Chat Discord bot relays messages from a channel you pick. Connect your Discord server under Settings first.`

const FREE_AND_PREMIUM = `The merged chat overlay is free for every platform above, together with themes, custom CSS, the chat monitor and dock, alert overlays and the alerts editor (custom HTML, CSS and JavaScript and GIF search included), chat commands, keyword triggers and timers with replies in Twitch and Kick chat, viewer points, the events feed, the credit roll, the browser extension and the developer API.

Premium is funded through Patreon and covers: moderation from the chat monitor, delegated moderators, text-to-speech with ElevenLabs voices (you bring your own ElevenLabs API key), YouTube stream selection, reading your own YouTube channel through the official YouTube API (members-only streams), shared chat between overlays, starting polls and predictions, viewer flairs, uploading your own images, GIFs and sounds for alerts, command replies and timers in YouTube chat, and connecting your own bot account. The current list is at ${SITE_URL}/upgrade.`

const LIMITS = `- YouTube: public live streams are found automatically. An unlisted stream works once its link is pasted into the source's settings. Members-only chat on your own channel needs premium official-API mode. Private streams of other channels do not work.
- TikTok is the platform most likely to see short interruptions when TikTok changes its web player.
- TikTok has no moderation or send API, so neither works for TikTok. Sending messages from the chat monitor works for Twitch, YouTube and Kick.
- Chat messages are deleted after about an hour. All-Chat is not a chat archive.
- Alerts cover Twitch, YouTube, Kick and TikTok events. On Kick that is subscriptions, gifted subs, hosts, KICKs gifts and follows.
- Command replies and timers post to Twitch, Kick and YouTube chat. TikTok and Discord chats can trigger a command, but cannot be replied to.
- All-Chat does not relay video. Sending one stream to several platforms is done by OBS or a restreaming service; All-Chat adds the merged chat, alerts and chat bot on top of any of them.`

const links = (): string => `## Guides

- [All guides](${SITE_URL}/guides): the table of contents for the guides below
- [OBS chat overlay](${SITE_URL}/obs-chat-overlay): add merged chat to OBS as a Browser Source
- [OBS chat dock](${SITE_URL}/obs-chat-dock): put the chat monitor into an OBS custom browser dock
- [TikTok LIVE chat overlay](${SITE_URL}/tiktok-live-chat-overlay): how TikTok LIVE chat is read, and its limits
- [Multistream chat](${SITE_URL}/multistream-chat): one chat for Twitch, YouTube, Kick, TikTok and Discord at once
- [Stream alerts](${SITE_URL}/stream-alerts): one alert box for Twitch, YouTube, Kick and TikTok events
- [Multistream chat bot](${SITE_URL}/multistream-chat-bot): commands, keyword triggers and timers for Twitch, YouTube and Kick chat
- [Compare](${SITE_URL}/compare): All-Chat next to other multistream chat tools
${VS_TOOLS.map(({ id, slug }) => `- [${getTranslations()(`guides.vs.${id}Heading`)}](${SITE_URL}/compare/${slug}): ${getTranslations()(`guides.vs.${id}MetaDescription`)}`).join('\n')}

## Blog

${POSTS.map(({ meta }) => `- [${meta.title}](${SITE_URL}/blog/${meta.slug}): ${meta.description}`).join('\n')}

## Docs

- [Get your overlay live](${SITE_URL}/docs#getting-started): sign in, create an overlay, add it to OBS
- [TikTok: how it works and its limits](${SITE_URL}/docs#tiktok)
- [Chat monitor](${SITE_URL}/docs#monitor): sending messages, display settings, YouTube re-discovery
- [Moderation](${SITE_URL}/docs#moderation): delete, timeout, ban and unban per platform, and approve or deny Twitch AutoMod holds
- [Polls, predictions and points](${SITE_URL}/docs#engagement)
- [Events and credit roll](${SITE_URL}/docs#events-credits)
- [Share an overlay](${SITE_URL}/docs#sharing)
- [Themes](${SITE_URL}/docs#themes) and [custom CSS](${SITE_URL}/docs#custom-css)
- [24/7 and IRL streams](${SITE_URL}/docs#24-7-irl)
- [Developer API](${SITE_URL}/docs/api): WebSocket stream of normalized chat messages and events for third-party tools
- [Premium](${SITE_URL}/upgrade): what Patreon supporters get

## Source code

- [GitHub repository](${REPO_URL})
- [License: AGPL-3.0](${REPO_URL}/blob/main/LICENSE)
- [Self-hosting](${REPO_URL}#self-hosting): run your own instance with Docker Compose
- [Browser extension source](https://github.com/caesarakalaeii/all-chat-extension)

## Optional

- [Browser extension for Chrome](${EXTENSION_CHROME_URL})
- [Browser extension for Firefox](${EXTENSION_FIREFOX_URL})
- [Patreon](${PATREON_PAGE_URL})
- [Discord community](${DISCORD_INVITE_URL})
- [Privacy policy](${SITE_URL}/legal/privacy)`

export function llmsTxt(): string {
  return `${HEADER}

${overview()}

**Platforms and how each one is read**

${PLATFORMS}

**Free and premium**

${FREE_AND_PREMIUM}

**Limits**

${LIMITS}

${links()}
`
}

const SETUP = `## Set up an overlay in OBS

1. Go to ${SITE_URL} and sign in with Twitch, YouTube or Kick.
2. In the dashboard, create an overlay.
3. Add a chat source for each platform you stream on. Discord sources need your Discord server connected under Settings first.
4. Pick a theme, or adjust fonts, spacing and colors in the Appearance panel. Custom CSS is under Advanced > Custom CSS.
5. Copy the overlay URL. It has the form ${OVERLAY_URL}.
6. In OBS, add a Browser Source and paste the URL. A size around 400 x 800 suits a chat panel.
7. Optional: tick "Shutdown source when not visible" in the Browser Source properties. All-Chat then stops reading the platforms while the source is hidden, after a grace period, and starts again when it is visible.

## Add the chat monitor as an OBS dock

1. In the overlay editor, copy the dock link. It has the form ${DOCK_URL}.
2. In OBS, open View > Docks > Custom Browser Docks.
3. Give the dock a name, paste the link into the URL field, click Apply and close the dialog.
4. Sign in once inside the dock. It keeps its own sign-in, separate from your browser.

Streamlabs custom browser docks take the same URL and the same steps. Without ?dock=1, ${MONITOR_URL} opens the full-width monitor in a browser tab.

The dock shows Chat and Activity as tabs; the Both tab stacks chat above activity in one dock. For two separate docks, end one link in ?dock=chat and the other in ?dock=activity: each shows only that panel, with no tabs.

## 24/7 and IRL streams

For an OBS instance that runs around the clock, add ?passive=true to the Browser Source URL. A passive overlay shows chat like a normal one but does not start YouTube capture on its own, so YouTube discovery cannot time out while you are offline. When you go live, open the chat monitor and press Rediscover if chat is not flowing yet. Capture keeps running while the monitor stays open.

## Alerts

Create an overlay of kind Alerts and add its URL to OBS as its own Browser Source. It uses the same chat sources as a chat overlay and shows Twitch subs, bits, raids and follows, YouTube Super Chats and memberships, Kick subscriptions, gifted subs, hosts, KICKs gifts and follows, and TikTok gifts. The Alerts section of the overlay editor opens on a default style for all events: one image or GIF (searched in the editor, pasted as a link, or uploaded with premium), a sound, a duration and a volume. Each event type can then get its own text with {username}, {amount}, {count} and {message} placeholders, its own media, or custom HTML, CSS and JavaScript, which runs in an isolated sandbox. Send test alert plays the alert in the editor preview and in OBS.

## Chat commands and timers

Commands are under Commands in the top bar. A command answers to a !name or to a keyword anywhere in a message, in every chat the overlays carry, and the reply goes to the chat the message came from. Replies are templates: {user}, {touser}, {query}, {count}, {random 1 6}, {pick a | b}, {time Europe/Berlin}, {clip}, {urlfetch https://...} and {js ...} for sandboxed JavaScript. A command can be limited to subscribers, VIPs, moderators or the streamer, has a cooldown, and can show its own alert (image, sound, text) on the alerts overlay. Timers post a message every X minutes, after every X chat messages, or both. Replies come from the All-Chat Bot or from the streamer's own account; a custom bot account is premium. Replies and timers are free in Twitch and Kick chat and premium in YouTube chat, where each one spends YouTube API quota.

## Moderation

Moderation runs from the chat monitor and is a premium feature. Twitch, Kick and Discord support delete, timeout, ban and unban. YouTube supports timeout and ban. TikTok has no moderation API. On Twitch, with the moderation log turned on, messages AutoMod holds for review appear in the monitor with one-click approve and deny buttons; an overlay setting also shows them inline in that overlay's chat, only to the signed-in streamer. Only the streamer can approve or deny them, not delegated moderators. YouTube has no API for messages it holds for review, so they cannot be shown or approved there. Stream info editing is also premium: the monitor view can change the stream's title and category while live. Twitch and Kick support title and category; YouTube supports the title and description of the live broadcast, with no game category there. A delegated moderator can edit stream info only when the streamer grants it per moderator. A streamer can invite delegated moderators, who act with their own platform accounts, so Twitch, YouTube and Kick check their moderator role on every action. On Discord the All-Chat bot acts, after checking that the moderator's own Discord roles allow the action.

## Polls, predictions and viewer points

Polls, predictions and viewer points work across every connected platform, not just Twitch. Turn them on in the overlay editor's Engagement section. Viewers join from chat (for example !vote 2) or on a participation page. Poll and prediction widgets are separate Browser Sources. Starting a poll or a prediction is premium, because the announcement is posted to chat and uses the platform's send quota. Earning points and taking part are free.

## Events and credit roll

The overlay can show events such as subs, resubs, gift subs, bits, raids, Super Chats, memberships and follows, chosen per platform. The credit roll is its own Browser Source: a scrolling thank-you to top subscribers, gifters, cheerers, raiders and new followers at the end of a stream.`

function faq(): string {
  const t = getTranslations()
  const entries = FAQ_MESSAGE_STEMS.map(
    (stem) => `### ${t(`marketing.faq.${stem}Question`)}\n\n${t(`marketing.faq.${stem}Answer`)}`
  )
  return `## FAQ\n\n${entries.join('\n\n')}`
}

export function llmsFullTxt(): string {
  return `${HEADER}

${overview()}

## Platforms and how each one is read

${PLATFORMS}

${SETUP}

## Free and premium

${FREE_AND_PREMIUM}

## Limits

${LIMITS}

${faq()}

${links()}
`
}
