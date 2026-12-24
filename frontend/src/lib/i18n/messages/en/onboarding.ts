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
 * The first-run tour and its steps.
 */

export const onboarding = {
  steps: {
    createOverlay: 'Create your overlay',
    connectSource: 'Connect a chat source',
    chooseTheme: 'Pick a theme',
    copyObs: 'Add it to OBS',
  },
  checklist: {
    title: 'Setup guide',
    allDone: 'All steps done!',
    progress: '{done} of {total} steps done',
    expand: 'Expand setup guide',
    minimize: 'Minimize setup guide',
    dismiss: 'Dismiss setup guide',
    // Renders straight after the step label inside VisuallyHidden, so the
    // leading space is what separates the two for a screen reader.
    stepDone: ' (done)',
    create: 'Create',
    showMe: 'Show me',
    openEditor: 'Open editor',
    copyLink: 'Copy link',
    copied: 'Copied!',
  },
  obs: {
    heading: 'In OBS:',
    // One whole sentence with two placeholders rather than three fragments:
    // the emphasised runs are OBS UI affordances, and the word order around
    // them is the first thing a second language rearranges.
    step1: 'In OBS, click {plus} under Sources and choose {browser}.',
    step1Plus: '+',
    step1Browser: 'Browser',
    step2: 'Paste the copied overlay link into the URL field.',
    step3:
      'Size the source to the area chat should fill (a tall, narrow box like 450×800 works well, not your full canvas), then drag it into place. Chat appears as soon as the overlay connects.',
  },
  // The chat MONITOR as a docked panel, which is a different OBS feature from
  // the browser source above: it renders beside the mixer for the streamer, not
  // on stream for viewers. Streamlabs takes the same URL through the same menu.
  obsDock: {
    // One whole sentence with the menu path as a single emphasised run, for the
    // reason obs.step1 gives: a second language rearranges the words around it.
    step1: 'In OBS, open {menu}.',
    step1Menu: 'View \u2192 Docks \u2192 Custom Browser Docks',
    step2:
      'Give the dock a name, paste the copied dock link into the URL field, then click Apply and close the dialog.',
    // The separate sign-in is the whole reason this step exists: the dock is its
    // own browser profile, so an already-signed-in browser does not count.
    step3:
      'The dock has its own sign-in \u2014 sign in once inside the panel and it stays signed in. Drag the panel where you want it; a narrow column beside Scenes and Sources works well.',
    splitTip:
      'Want chat and activity visible at once? Pick the Both tab in the dock. For two separate docks instead, end one link in dock=chat and the other in dock=activity instead of dock=1.',
  },
  extras: {
    heading: 'Optional: go further',
    ttsTitle: 'Text-to-speech',
    ttsBody: 'Read chat aloud. Browser voices are free; ElevenLabs voices are Premium.',
    moderationTitle: 'Moderate from your overlay',
    moderationBody:
      'Delete, timeout, ban and unban from the Monitor View button at the top of the editor. Full controls on Twitch, Kick and Discord; timeout and ban on YouTube; one-click approve or deny for Twitch AutoMod holds. (Premium)',
    moderatorsTitle: 'Let your mods help',
    moderatorsBody:
      'Hand the Monitor View to your existing moderators under Moderators. They act with their own platform accounts, and they never need Premium themselves. (Premium)',
    sharedChatTitle: 'Shared chat',
    sharedChatBody:
      'Combine several channels into one conversation via the Share Overlay button. (Premium)',
    streamSelectionTitle: 'YouTube stream selection',
    streamSelectionBody:
      'Pick exactly which broadcast an overlay listens to, per YouTube source in Sources. (Premium)',
    youtubeOfficialApiTitle: 'Unlisted and members-only YouTube streams',
    youtubeOfficialApiBody:
      'Switch on Official YouTube API on a YouTube source in Sources, and your own channel is read through your YouTube connection: unlisted and members-only streams are found automatically. (Premium)',
    bubbleColorsTitle: 'Differently-coloured bubbles',
    bubbleColorsBody:
      'Give each platform its own bubble colour, or cycle a palette down the feed, under Bubble colors in Appearance. Free.',
    adBreaksTitle: 'Twitch ad break notices',
    adBreaksBody:
      'The monitor’s Activity & Events shows when a Twitch ad break starts, scheduled or manual, so you can pause. Turn it on from the banner in the monitor. Free.',
    alertsOverlayTitle: 'Alert overlays',
    alertsOverlayBody:
      'Pop up subs, bits, raids, Super Chats and TikTok gifts on stream as their own OBS source, with a test button to line them up. Free.',
    alertsEditorTitle: 'Custom alerts editor',
    alertsEditorBody:
      'Give every alert its own text, GIF and sound, search GIFs right in the editor, or write your own HTML, CSS and JavaScript for it. Free.',
    goalOverlayTitle: 'Goal overlays',
    goalOverlayBody:
      'A progress bar toward a follower, subscriber, bits or Super Chat goal that fills up live on stream.',
    listOverlayTitle: 'Leaderboard overlays',
    listOverlayBody:
      'Rank your top cheerers, gifters or Super Chatters of the last 30 days on stream, updated with every new one.',
    mediaUploadsTitle: 'Upload your own media',
    mediaUploadsBody:
      'Premium: upload your own images, GIFs and sounds for alerts and command alerts. Pasting a link and searching GIFs stay free.',
    chatCommandsTitle: 'Chat commands',
    chatCommandsBody:
      'Custom !commands and keyword triggers for every chat: reply as you, clip your Twitch stream on cue, show your own alert (image, sound, text) on your alerts overlay, and use variables, web lookups or JavaScript in replies. Replies in YouTube chat are premium.',
    youtubeCommandRepliesTitle: 'Command replies in YouTube chat',
    youtubeCommandRepliesBody:
      'Premium: your chat commands and timers answer in YouTube chat too, not only on Twitch and Kick.',
    customChatBotTitle: 'Your own chat bot',
    customChatBotBody:
      'Premium: connect your own bot account on Twitch, Kick or YouTube, and command replies and timers go out under your bot’s name.',
    flairsTitle: 'Viewer flairs',
    flairsBody:
      'Premium cosmetics for chatters, like animated name gradients, under Flairs in the navigation.',
    streamInfoTitle: 'Stream info editing',
    streamInfoBody:
      "Change your stream's title and category right from the Monitor View, on Twitch and Kick; on YouTube the title (and description). Let a trusted moderator do it under Moderators. (Premium)",
    streamDeckTitle: 'Stream Deck buttons',
    streamDeckBody:
      'Drive polls, predictions and canned messages from a physical button. Link a Stream Deck or StreamController under Paired devices — nothing to copy or paste. Starting a poll or prediction is still Premium.',
    languageTitle: 'Use All-Chat in your language',
    languageBody:
      'Switch the interface language under Settings. German, French and Spanish are available, and the choice is remembered per browser.',
    // Beta-tester surface (ADR-0063): only rendered when the viewer holds the
    // beta-tester role, so the copy names the role, not the price.
    translateTitle: 'Help translate All-Chat',
    translateBody:
      'Beta testers can translate the interface into other languages under Translate in the navigation. Everything is reviewed before it goes live.',
    seePremium: 'See everything Premium includes',
    done: 'Done',
    skip: 'Skip',
  },
  finale: {
    title: "You're live! 🎉",
    body: 'Questions, feedback, or theme requests? Our community is happy to help.',
    joinDiscord: 'Join the Discord',
    finish: 'Finish',
  },
  dismissDialog: {
    title: 'Hide the setup guide?',
    body: 'You can restart it anytime from Settings → Setup guide.',
    keep: 'Keep it',
    hide: 'Hide guide',
  },
  createDialog: {
    title: 'Create your overlay',
    body: "Give it a name — you'll connect your chat right after.",
    nameLabel: 'Overlay name',
    cancel: 'Cancel',
    submit: 'Create overlay',
    submitting: 'Creating…',
    failedToast: 'Could not create the overlay',
  },
} as const
