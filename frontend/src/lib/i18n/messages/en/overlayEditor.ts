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
 * The overlay editor: canvas, inspector, appearance controls and the theme
 * marketplace.
 */

export const overlayEditor = {
  nav: {
    settingsLabel: 'Overlay settings',
    // The count is a placeholder rather than an appended `({n})`: the
    // parentheses are punctuation a language may render differently.
    advancedCount: 'Advanced ({count})',
  },
  previewBackdrop: {
    heading: 'Backdrop',
    appBackground: 'Preview on app background',
    lightBackground: 'Preview on light background',
    chromaGreen: 'Preview on chroma green',
    customColor: 'Custom preview background color',
  },
  settingsSearch: {
    label: 'Search settings',
    placeholder: 'Search settings… (e.g. badge, fade, banned words)',
    clearLabel: 'Clear search',
    resultsLabel: 'Matching settings',
    noResults: 'No settings match “{query}”',
  },
  // The appearance groups in src/components/appearance/. Each group is its own
  // second-level namespace, keyed by the group the control is rendered in
  // rather than by the setting it writes. Keys stay three levels deep at most
  // (docs/frontend/I18N.md), so there is no shared `appearance` level.
  background: {
    overlayHeading: 'Overlay background',
    overlayColor: 'Overlay background',
    bubbleHeading: 'Bubble background',
    bubbleColor: 'Bubble background',
    borderColor: 'Border color',
    borderRadius: 'Border radius',
    borderWidth: 'Border width',
    padding: 'Padding',
    messageGap: 'Message gap',
    avatarGap: 'Avatar gap',
    backdropBlur: 'Backdrop blur',
  },
  colors: {
    message: 'Message color',
    username: 'Username color',
    timestamp: 'Timestamp color',
  },
  sizing: {
    avatarSize: 'Avatar size',
    badgeSize: 'Badge size',
    emoteScale: 'Emote scale',
    emoteScaleNote:
      'Emote scale applies to third-party emotes (7TV, BTTV, FFZ). Standard emoji are not affected.',
    overlayScale: 'Overall size',
    overlayScaleNote:
      'Scales the whole chat: text, avatars, badges, emotes and spacing together. Raise it when the chat is too small to read on a large browser source.',
  },
  events: {
    sizeModifier: 'Size modifier',
    // Keyed by the VisualSettings field the row toggles, so the render site
    // looks the label up from the row it is already iterating.
    showSuperChat: 'Super Chat',
    showSubscriptions: 'Subscriptions',
    showRaids: 'Raids',
    showBits: 'Bits',
    showMembershipGift: 'Membership Gift',
  },
  typography: {
    bodyFont: 'Body Font',
    usernameFont: 'Username Font',
    timestampFont: 'Timestamp Font',
    fontWeight: 'Font Weight',
    fontWeightPlaceholder: 'Select weight…',
    // Suffixed with the CSS font-weight value the option writes, so the picker
    // looks each label up from the value it already has.
    fontWeight100: '100 Thin',
    fontWeight300: '300 Light',
    fontWeight400: '400 Regular',
    fontWeight500: '500 Medium',
    fontWeight600: '600 SemiBold',
    fontWeight700: '700 Bold',
    fontWeight800: '800 ExtraBold',
    fontWeight900: '900 Black',
    bodySize: 'Body Size',
    usernameSize: 'Username Size',
    timestampSize: 'Timestamp Size',
    // Describes each size input to a screen reader, so it is copy: a language
    // may abbreviate or order the unit differently.
    pixelUnit: 'px',
    textShadow: 'Text Shadow',
    textShadowNone: 'None (default)',
    textShadowSoft: 'Soft shadow',
    textShadowStrong: 'Strong shadow',
    textShadowOutline: 'Outline',
    textShadowCustom: 'Custom',
    outlineThickness: 'Outline thickness',
    textShadowNote:
      'Keeps chat readable over bright gameplay. Try it with a light preview backdrop.',
    lineHeight: 'Line Height',
    letterSpacing: 'Letter Spacing',
  },
  visibility: {
    // Keyed by the VisualSettings field each toggle writes.
    showAvatars: 'Show avatars',
    showBadges: 'Show badges',
    showTimestamps: 'Show timestamps',
    showEmotes: 'Show emotes',
    showUsername: 'Show username',
    showPlatformBadge: 'Show platform badge',
    showPlatformIndicators: 'Show platform indicators',
    showPronouns: 'Show pronouns',
    position: 'Position',
    style: 'Style',
    beforeUsername: 'Before username',
    afterUsername: 'After username',
    styleText: 'Text',
    styleIcon: 'Icon',
    pronounPillColor: 'Pill color',
  },
  filters: {
    blockedUsernames: 'Blocked usernames',
    blockedUsernamesPlaceholder: 'Type username, press Enter',
    addCommonBots: 'Add common bots',
    blockedKeywords: 'Blocked keywords',
    blockedKeywordsPlaceholder: 'Type keyword or regex, press Enter',
    keywordAction: 'When a keyword matches',
    keywordActionHide: 'Hide whole message',
    keywordActionMask: 'Mask the word (****)',
    keywordActionNote:
      'Masking happens on the server, so the extension and every overlay see the censored text. Patterns the server cannot compile are left as they are.',
    removeTag: 'Remove {tag}',
    hideCommands: 'Hide bot commands (!)',
    // sectionRegistry.ts duplicates this label so the editor settings search
    // can index it while the section is unmounted, and sectionRegistry.test.ts
    // fails if the two disagree.
    hideSayHi: 'Hide YouTube "said hi" greetings',
    hideSayHiNote:
      'Only YouTube messages whose entire text is the greeting posted by the vertical-stream “Say hi!” button. Hidden messages also make no sound and are not read by TTS.',
    sayHiPhrases: 'Extra “said hi” phrases',
    sayHiPhrasesPlaceholder: 'Type phrase, press Enter',
    sayHiPhrasesNote:
      'The button’s text is localised, so add what it posts in your language — for example the German phrase.',
    minMessageLength: 'Min message length',
    // Suffixed onto the slider's number by SliderControl. The leading space is
    // the separator and is part of the copy.
    charsUnit: ' chars',
  },
  bubbleColors: {
    userColorHeading: 'Colour bubbles by username',
    userColorBody:
      'Each message takes its chatter’s username colour on the bubble. Colourless chatters get an auto-assigned colour.',
    userColorToggle: 'Use username colours',
    userColorModeBackground: 'Fill',
    userColorModeBorder: 'Outline',
    userColorOpacity: 'Fill opacity',
    userColorOpacityNote:
      'Applies to flat colours; gradient names fill the bubble opaque. Outline always uses its own 2px width.',
    lockedNotice:
      'Different bubble colours per platform, or a palette cycled down the feed, are a {emphasis} feature.',
    lockedNoticeEmphasis: 'Premium',
    perPlatformHeading: 'Per platform',
    perPlatformBody:
      'Tell sources apart at a glance. Unset platforms keep the normal bubble background.',
    resetPlatform: 'Reset {platform} bubble colour',
    paletteHeading: 'Palette',
    paletteBody:
      'Two or more colours, cycled down the feed. A row keeps its colour while it is on screen. Needs at least two to take effect.',
    swatchLabel: 'Colour {index}',
    removeSwatch: 'Remove colour {index}',
    addSwatch: 'Add colour',
    singleSwatchNote:
      'One colour behaves the same as Bubble background. Add a second to start cycling.',
  },
  sounds: {
    scopeNote:
      'These sounds play on your public OBS overlay, for everyone watching your stream. Want a private alert only you hear when new activity arrives (channel-point redeems, a TikTok Rose, and so on)? Open the Monitor view and turn on Activity sound in its Display menu. That is a separate setting and stays on that device.',
    enable: 'Enable notification sounds',
    preset: 'Sound preset',
    // The preset display names are in common.soundPresets.*: the monitor view's
    // private activity sound renders the same three.
    volume: 'Volume',
    test: 'Test sound',
    cooldown: 'Cooldown',
    // Suffixed onto the slider's number; the leading space is the separator.
    millisecondsUnit: ' ms',
    customUrl: 'Custom sound URL',
    customUrlUpsell: '— Upload your own notification sound ({emphasis})',
    customUrlUpsellEmphasis: 'Premium',
    customUrlPlaceholder: 'https://example.com/sound.mp3',
  },
  tts: {
    // Rendered by SubSectionHeader, which does not transform the text: the
    // upper case is in the copy, and a language with different casing rules
    // needs to be able to change it.
    sectionVoice: 'VOICE',
    sectionAdvanced: 'ADVANCED (ELEVENLABS)',
    sectionThrottling: 'THROTTLING',
    sectionContent: 'CONTENT',
    sectionPriority: 'PRIORITY',
    enable: 'Enable text-to-speech',
    unsupported: 'This browser does not support text-to-speech.',
    provider: 'Voice provider',
    providerBrowser: 'Browser (free)',
    providerElevenLabs: 'ElevenLabs (premium)',
    // Follows a <PremiumUpsellLink />, which carries its own copy. One key
    // rather than three: the three sites were byte-identical.
    upsellSuffix: 'to use ElevenLabs voices.',
    browserVoice: 'Voice',
    browserVoiceDefault: 'Default',
    browserVoiceNote: 'Browser voice — list depends on your OS/browser.',
    volume: 'Volume',
    rate: 'Speech rate',
    pitch: 'Pitch',
    test: 'Test voice',
    filterMode: 'Which messages are spoken',
    // Suffixed with the tts_filter_mode value the option writes.
    filterModeAll: 'All',
    filterModeSample: 'Sample',
    filterModePriorityOnly: 'Priority-only',
    sampleRate: 'Sample rate',
    sampleRateNote: 'Chance a non-priority message is spoken.',
    maxQueue: 'Max queue length',
    messagesPerMinute: 'Messages per minute',
    userCooldown: 'Per-user cooldown',
    staleness: 'Drop messages older than',
    // Suffixed onto a NumberControl's number; the leading space is the
    // separator and is part of the copy.
    secondsUnit: ' s',
    charsUnit: ' chars',
    readUsername: 'Read username',
    readPlatform: 'Read platform name',
    maxMessageLength: 'Max message length',
    skipEmoteOnly: 'Skip emote-only messages',
    skipLinks: 'Skip link-only messages',
    platforms: 'Platforms',
    priorityEvents: 'Announce priority events',
    priorityBitsMin: 'Minimum bits to announce',
    apiKeyLabel: 'ElevenLabs API key',
    apiKeyPlaceholder: 'sk-...',
    apiKeyEncrypted: 'Your key is encrypted server-side and never returned.',
    saveKey: 'Save key',
    savingKey: 'Saving…',
    keySaved: 'Key saved and encrypted. Click Test key to verify.',
    testKey: 'Test key',
    testingKey: 'Testing…',
    removeKey: 'Remove key',
    removingKey: 'Removing…',
    confirmRemoveKey: 'Confirm remove',
    // One sentence with all three numbers in it. It rendered as five sibling
    // nodes, which a language ordering the count after the unit cannot
    // reassemble. `remaining` and `limit` arrive pre-formatted.
    quota: '{remaining} / {limit} characters this month ({percent}%)',
    quotaUnknown: 'Click Test key to see your remaining quota.',
    elevenLabsVoice: 'ElevenLabs voice',
    voicesLoading: 'Loading voices…',
    voicesError: 'Could not load voices',
    voicesPending: 'Voices will load shortly…',
    voicesNeedKey: 'Enter your API key above to load voices.',
    voicesEmpty: 'No voices available',
    saveVoice: 'Save voice',
    savingVoice: 'Saving voice…',
    obsUrlNote: 'Paste this URL into OBS as your browser source to enable ElevenLabs TTS.',
    obsUrlLabel: 'OBS URL — copy and paste into OBS browser source',
    copyObsUrl: 'Copy OBS URL',
    regenerateObsUrl: 'Regenerate URL',
    regeneratingObsUrl: 'Regenerating…',
    regenerateConfirmTitle: 'Regenerate OBS URL?',
    regenerateConfirmBody:
      'This invalidates the current OBS URL. You’ll need to paste the new URL into OBS.',
    cancel: 'Cancel',
    // Inline errors on the API key form, shown next to the field rather than as
    // a toast.
    apiKeyEmptyError: 'API key cannot be empty.',
    pickVoiceError: 'Pick a voice before saving.',
    saveKeyError: 'Could not save. Try again.',
    apiKeySavedToast: 'API key saved.',
    apiKeySaveFailedToast: 'Could not save key',
    // Shown as the toast description when the rejected value is not an Error,
    // so there is no message to surface.
    networkErrorDetail: 'network error',
    apiKeyRemovedToast: 'API key removed.',
    apiKeyRemoveFailedToast: 'Could not remove key. Try again.',
    // One toast per ElevenLabs status code from the key test. 401 and 422 say
    // the same thing today but are distinct outcomes, so they share a key only
    // because the sentence is identical, not because the causes are.
    testInvalidKeyToast: 'Invalid API key',
    // U+2014 em dash.
    testRateLimitedToast: 'Rate-limited \u2014 try again in a minute',
    testUnreachableToast: 'Could not reach ElevenLabs. Check your connection.',
    testUnavailableToast: 'ElevenLabs service unavailable',
    voiceUpdatedToast: 'Voice updated.',
    voiceSaveFailedToast: 'Could not save voice',
    obsUrlCopiedToast: 'OBS URL copied.',
    obsUrlCopyFailedToast: 'Could not copy URL.',
    obsUrlRegeneratedToast: 'New OBS URL copied to clipboard.',
    obsUrlRegenerateFailedToast: 'Could not regenerate URL. Try again.',
  },
  colorPicker: {
    swatchLabel: 'Pick color for {label}',
    popoverTitle: 'Color for {label}',
    hexLabel: 'Hex value for {label}',
  },
  fontPicker: {
    placeholder: 'Select font…',
    // Fallback accessible name when a caller passes no aria-label.
    defaultLabel: 'Font family',
    openLabel: 'Open font picker',
    empty: 'No fonts found',
    systemGroup: 'System Fonts',
    googleGroup: 'Google Fonts',
  },
  themeMarketplace: {
    // Two title keys, not a qualifier concatenated onto a shared noun phrase:
    // see the comment in __tests__/overlayEditor.test.ts.
    title: 'Theme Marketplace',
    titleCreditRoll: 'Credit Roll Theme Marketplace',
    description: 'Browse and apply custom CSS themes for your overlay',
    descriptionCreditRoll: 'Browse and apply custom CSS themes for your credit roll',
    loading: 'Loading themes',
    loadingEllipsis: 'Loading themes...',
    errorTitle: 'Error Loading Themes',
    emptyTitle: 'No themes found',
    emptyBody: 'Try adjusting your filters',
    showingCount: 'Showing {shown} of {total} themes',
    applyTheme: 'Apply Theme',
    clearFilters: 'Clear Filters',
    searchLabel: 'Search themes',
    searchPlaceholder: 'Search themes...',
    sync: 'Sync',
    syncTitleInline: 'Force refresh themes from GitHub (Admin)',
    syncLabel: 'Force refresh themes from GitHub',
    syncTitle: 'Force refresh themes (Admin)',
    closeLabel: 'Close theme marketplace',
  },
  // The list of platforms feeding this overlay, and the per-source card.
  sources: {
    chatViaEventsub: 'Chat via EventSub',
    reconnectChat: 'Reconnect to enable chat',
    revoke: 'Revoke',
    configureRelay: 'Configure relay',
    streamSelection: 'Stream selection',
    removeLabel: 'Remove {channel}',
    removeConfirmTitle: 'Remove source?',
    // {emphasis} is the channel name, which the render site wraps in <strong>.
    removeConfirmBody:
      'Remove {emphasis} from this overlay. Chat messages from this source will stop appearing.',
    remove: 'Remove',
    cancel: 'Cancel',
    empty: 'No sources added yet. Add a platform below.',
    sharedHeading: 'Shared Overlays',
    sharedOwner: "{owner}'s overlay",
    add: '+ Add',
  },
  // YouTube channels can have several concurrent live streams; this panel picks
  // which one the overlay follows.
  streamSelection: {
    strategyLabel: 'Stream selection strategy',
    strategyHint:
      'When this channel has multiple concurrent live streams, choose which one to monitor.',
    // Appended to a non-default option's label while the account is not
    // premium. The leading space is part of the copy.
    premiumSuffix: ' (Premium)',
    // Follows the <PremiumUpsellLink /> element, so it opens with a space.
    upsellSuffix: ' to use advanced stream selection.',
    locked: 'Non-default strategies require a premium subscription.',
    matchLabel: 'Title keyword',
    matchPlaceholder: 'e.g. synthwave, lofi, jazz',
    firstFoundLabel: 'First found',
    firstFoundDescription: 'Picks the first live stream (default)',
    mostViewersLabel: 'Most viewers',
    mostViewersDescription: 'Picks the stream with the highest viewer count',
    fewestViewersLabel: 'Fewest viewers',
    fewestViewersDescription: 'Picks the stream with the lowest viewer count',
    titleMatchLabel: 'Title match',
    titleMatchDescription: 'Picks the first stream whose title contains a keyword',
    titleMatchAllLabel: 'Title match (all)',
    titleMatchAllDescription: 'Monitors all streams whose title contains a keyword',
    allLabel: 'All streams',
    allDescription: 'Monitors all concurrent live streams simultaneously',
  },
  // A pasted link pins one YouTube video. Unlisted streams are readable by id
  // but never listed on the channel page, so discovery alone cannot find them.
  streamLink: {
    label: 'Stream link',
    description:
      'Paste the link or video ID of an unlisted stream. Unlisted streams never show up on the channel page, so All-Chat cannot find them on its own.',
    placeholder: 'e.g. https://youtu.be/dQw4w9WgXcQ',
    currentPin: 'Pinned stream: {videoId}',
    notPinned: 'No stream pinned. All-Chat follows what the channel page shows as live.',
    save: 'Save link',
    saving: 'Saving…',
    clear: 'Clear link',
    saveFailed: 'Could not save the stream link. Please try again.',
  },
  // Premium per-source opt-in: the channel is read through the owner's own
  // YouTube connection (Data API), which sees unlisted and members-only streams.
  officialApi: {
    label: 'Official YouTube API',
    description:
      'Reads unlisted and members-only streams through your own YouTube connection. Only works for a channel you own and have connected to All-Chat.',
    // Follows the <PremiumUpsellLink /> element, so it opens with a space.
    upsellSuffix: ' to read unlisted and members-only streams through the official API.',
    lapsed:
      'Your premium has ended, so this channel is read without the official API until you upgrade again. You can still switch it off.',
    saveFailed: 'Could not change the official API setting. Please try again.',
  },
  // Merging a channel's simultaneous vertical (Shorts) broadcast into the overlay.
  verticalCompanion: {
    label: 'Merge my vertical stream',
    description:
      'Streaming landscape and vertical at the same time gives your channel two broadcasts with separate chats. All-Chat merges the vertical one into this overlay when it has the same title as your main stream or its title says so (Vertical, Portrait, #shortslive).',
    unmarkedLabel: 'My vertical stream has a different title',
    unmarkedDescription:
      'Merge a second live broadcast on this channel even when its title neither matches your main stream nor says it is vertical.',
    multiStreamNote: 'Your stream selection already follows every live broadcast on this channel.',
    saveFailed: 'Could not change the vertical stream setting. Please try again.',
  },
  // Relaying All-Chat messages back out to a Discord channel.
  relay: {
    loopFilter: 'Loop filter: active — Discord messages are never relayed back to Discord.',
    enable: 'Enable relay',
    outboundChannelLabel: 'Outbound channel',
    selectChannel: 'Select a channel...',
  },
  // Viewer points, the earn-rate grid, the OBS poll/prediction widgets and the
  // Twitch native-mirroring opt-in. Saved against the engagement service, so
  // this panel is independent of Save Configuration.
  engagement: {
    loadError: 'Could not load engagement settings. Reload the page to try again.',
    enablePoints: 'Enable viewer points',
    announceRounds: 'Announce new rounds in chat',
    announceRoundsHint:
      'Posts the question, numbered options and the participate link to your chat when a round starts. Needs the “advanced controls” send permission (the same grant the Monitor view’s chat sending uses) — without it the announcement is skipped.',
    // The four command placeholders are chat commands, not copy. The render site
    // re-wraps each in <code>; see the copy lock for why the sentence is whole.
    pointsExplainer:
      'Viewers earn {pointsName} by supporting the stream (subs, bits, donations, gifts) and by keeping the participation page open, and wager them on predictions. Run polls and predictions from the Monitor View; viewers join straight from chat ({voteCommand} or just {bareVote}, {predictCommand}) or the participation page — no install required.',
    pointsNameLabel: 'Points name',
    pointsNamePlaceholder: 'Points',
    save: 'Save Engagement Settings',
    saving: 'Saving...',
    bitsMultiplierLabel: 'Points per bit',
    bitsMultiplierHint: 'Twitch cheers',
    usdMultiplierLabel: 'Points per USD',
    usdMultiplierHint: 'donations & Super Chats',
    subHighLabel: 'Tier 3 sub',
    subHighHint: 'Twitch Tier 3',
    subMediumLabel: 'Tier 2 sub',
    subMediumHint: 'Twitch Tier 2',
    subLowLabel: 'Base sub / member',
    subLowHint: 'Tier 1, Prime, Kick & YouTube members',
    giftPerSubLabel: 'Per gifted sub',
    giftPerSubHint: 'awarded to the gifter',
    chatPerMinuteLabel: 'Chatting, per minute',
    chatPerMinuteHint: 'active chatters',
    watchPerMinuteLabel: 'Participation page, per min',
    watchPerMinuteHint: 'while the viewer keeps the participate page open (not stream-watch time)',
    // Appended to a hint for a dimension that has no producer yet. The leading
    // space is part of the copy.
    comingSoonSuffix: ' (coming soon)',
    invalidValue: 'Invalid value for "{field}"',
    mustBeWhole: '"{field}" must be a whole number',
    linksHeading: 'Widget & viewer links',
    pollWidgetLabel: 'OBS poll widget',
    pollWidgetDescription: 'Browser source that shows the live poll',
    predictionWidgetLabel: 'OBS prediction widget',
    predictionWidgetDescription: 'Browser source that shows the live prediction',
    participateLabel: 'Viewer participation page',
    participateDescription: 'Viewers vote, wager and check their balance — no install needed',
    copyLink: 'Copy link',
    copiedLink: 'Copied!',
    copyLinkFailed: 'Could not copy the link',
    browserSourceHint:
      'In OBS/Streamlabs: add a {emphasis}, paste a widget URL, and set it to your canvas size (e.g. 1920×1080). The widgets are transparent and only appear while a round is live.',
    browserSourceHintEmphasis: 'Browser Source',
    participateShareHint:
      'Share the participation link with mobile viewers — put it on-screen or in your channel panels so they can join without the extension.',
    mirroringHeading: 'Twitch native mirroring',
    mirroringBody:
      'Mirror your native Twitch polls & predictions onto All-Chat overlays (read-only — viewers still vote in Twitch). Opt-in; it adds read-only Twitch scopes and takes effect after the next channel sync (a stream restart or re-adding the source).',
    enableMirroring: 'Enable Twitch mirroring',
  },
  // Attaching a new platform to the overlay: the OAuth buttons, the Discord
  // guild/channel dialogs, the TikTok username dialog and the admin escape hatch.
  addSource: {
    intro: 'Connect a platform to this overlay.',
    connectTwitch: 'Connect Twitch',
    connectYoutube: 'Connect YouTube',
    connectKick: 'Connect Kick',
    connectTiktok: 'Connect TikTok',
    // Owncast instances serve one stream each, so the ask is the server's base
    // URL; the others take a channel name like TikTok's username.
    connectOwncast: 'Connect Owncast',
    connectGoodgame: 'Connect GoodGame',
    connectPicarto: 'Connect Picarto',
    connectAltstream: 'Connect Altstream',
    connectFacebook: 'Connect Facebook Page',
    connectInstagram: 'Connect Instagram',
    channelTitle: 'Connect {platform}',
    owncastBody:
      'An Owncast server streams one channel. Enter its base URL (e.g. https://watch.example.com) and we will follow its chat.',
    channelBody: "No login step here. Enter the channel name and we'll pull its live chat.",
    owncastPlaceholder: 'https://watch.example.com',
    channelPlaceholder: 'Channel name',
    connectDiscord: 'Connect Discord',
    // {emphasis} is the link to /settings.
    discordNeedsServer: 'Connect a Discord server in {emphasis} first to add Discord sources.',
    discordNeedsServerEmphasis: 'Settings',
    channelLabel: 'Channel',
    selectChannel: 'Select a channel...',
    back: 'Back',
    cancel: 'Cancel',
    add: 'Add',
    // Two spellings of the same word, deliberately. The Discord dialog rendered
    // three dots and the TikTok one a real ellipsis; unifying them would change
    // what is on screen, which this migration does not do.
    addingEllipsis: 'Adding...',
    adding: 'Adding\u2026',
    tiktokTitle: 'Connect TikTok',
    // The apostrophes are U+0027: the render site wrote &apos;, not ’.
    tiktokBody:
      "TikTok has no login step here. Enter the creator's username and we'll pull their live chat.",
    tiktokPlaceholder: '@username',
    adminSummary: 'Admin: manual channel ID',
    adminYoutubePlaceholder: '@handle, channel URL, or UC\u2026',
    adminChannelPlaceholder: 'Channel ID or username',
    adminAdd: 'Add manually',
    adminResolving: 'Resolving\u2026',
  },
  // The editor page itself: its load states, the header actions, the OBS URL
  // controls, the browser-extension card and the two overlay-sharing dialogs.
  page: {
    loadingEditor: 'Loading editor...',
    notFound: 'Overlay not found',
    returnToDashboard: 'Return to Dashboard',
    back: 'Back',
    monitorView: 'Monitor View',
    monitorViewTitle: 'Open the readable chat & activity monitor in a new tab',
    eventSettings: 'Event Settings',
    credits: 'Credits',
    clone: 'Clone',
    cloning: 'Cloning\u2026',
    rename: 'Rename overlay',
    renameLabel: 'Overlay name',
    copyObsUrl: 'Copy OBS URL',
    copiedObsUrl: 'Copied!',
    obsHelpTrigger: 'How do I add this to OBS?',
    obsHelpTitle: 'Add the overlay to OBS',
    // The monitor as a docked panel. "Dock" rather than "OBS" because
    // Streamlabs takes the same URL, and the distinction that matters here is
    // panel-beside-the-mixer versus source-on-stream.
    copyDockUrl: 'Copy dock URL',
    copiedDockUrl: 'Copied!',
    dockHelpTrigger: 'How do I dock chat in OBS?',
    dockHelpTitle: 'Add the chat monitor as an OBS dock',
    shareOverlay: 'Share Overlay',
    resetToThemeDefaults: 'Reset to theme defaults',
    extensionHeading: 'Browser Extension Overlay',
    extensionActive: 'Active',
    extensionActiveBody:
      'This overlay is shown to viewers via the browser extension at allch.at/c/caesarlp.',
    extensionInactiveBody: 'Set this as the overlay shown to viewers via the browser extension.',
    extensionDeactivate: 'Deactivate',
    extensionSetActive: 'Set Active',
    premiumRequiredTitle: 'Premium Feature',
    // {upgradeLink} and {discordLink} are rendered as links by the call site,
    // with their text coming from the two sibling keys below.
    premiumRequiredBody:
      'Sharing your overlay is a premium feature. {upgradeLink} to share your chat with other streamers.',
    premiumUpgradeLink: 'Upgrade your account',
    questionsJoin: 'Questions? Join our {discordLink}.',
    discordCommunityLink: 'Discord community',
    close: 'Close',
    upgrade: 'Upgrade',
    shareTitle: 'Share Overlay',
    // {emphasis} is the overlay name, which the render site emboldens. The
    // apostrophe is U+0027: the render site wrote &apos;.
    shareBody:
      "Enter the Twitch username of the person you want to share {emphasis} with. They'll receive a request they can accept or decline.",
    shareRecipientLabel: 'Twitch username',
    shareRecipientPlaceholder: 'e.g. somestreamer',
    shareCancel: 'Cancel',
    shareSend: 'Send Request',
    shareSending: 'Sending...',
    applyThemeTitle: 'Apply theme?',
    applyThemeBody: 'Loading this theme will reset your visual customizations. Continue?',
    applyThemeCancel: 'Cancel',
    applyThemeContinue: 'Continue',
    saveConfiguration: 'Save Configuration',
    savingConfiguration: 'Saving...',
  },
  // The "Send test alert" control on an alerts overlay (ADR-0070).
  // The goal overlay's editor (issue #955, ADR-0072).
  goalMetrics: {
    followers: 'Twitch followers',
    subscribers: 'YouTube subscribers',
    bits: 'Twitch bits',
    super_chat: 'YouTube Super Chats',
  },
  goalStatus: {
    reconnect:
      'The last count failed: reconnect this channel on your account so All-Chat can read it.',
    hidden: 'This YouTube channel hides its subscriber count, so the goal cannot read it.',
  },
  goalEditor: {
    current: 'Now at {current} of {target}.',
    metricLabel: 'What the bar counts',
    polledHint:
      'Read from the platform about once a minute while the overlay is open in OBS. YouTube rounds large subscriber counts.',
    countedHint: 'Counted from every cheer or Super Chat this overlay receives.',
    titleLabel: 'Title (optional)',
    targetLabel: 'Target',
    startLabel: 'Starting value',
    startHintPolled: 'Shown until the first count arrives.',
    startHintCounted: 'Added to what this overlay counts, for progress made before it existed.',
    resetLabel: 'Reset counted progress on save',
    save: 'Save goal',
    saving: 'Saving...',
    saved: 'Goal saved',
    saveFailed: 'Could not save the goal',
    loadFailed: 'Could not load the goal',
  },
  // The list overlay's editor (issue #955, ADR-0072).
  listCategories: {
    bits: 'Bits cheered',
    gifts: 'Subs and memberships gifted',
    super_chat: 'Super Chats',
  },
  listEditor: {
    body: 'Ranks the supporters of the last 30 days. Every new cheer, gift or Super Chat updates it live.',
    categoryLabel: 'Ranked by',
    titleLabel: 'Title (optional)',
    limitLabel: 'Ranks shown (1 to {max})',
    save: 'Save leaderboard',
    saving: 'Saving...',
    saved: 'Leaderboard saved',
    saveFailed: 'Could not save the leaderboard',
    loadFailed: 'Could not load the leaderboard',
  },
  alertTest: {
    body: 'Send a test alert to this overlay. It plays in OBS and on every open overlay page, just like a real one.',
    send: 'Send test alert',
    sending: 'Sending...',
    sent: 'Test alert sent',
    failed: 'Could not send the test alert',
  },
  // The per-event alert profile editor of an alerts overlay (issue #954).
  alertsEditor: {
    loading: 'Loading alert profiles...',
    loadFailed: 'Could not load the alert profiles.',
    retry: 'Try again',
    eventTypeLabel: 'Event type',
    enabledLabel: 'Show this alert',
    templateLabel: 'Alert text',
    templateHint: 'These placeholders are filled in for each alert:',
    placeholderUsername: 'who triggered it',
    placeholderAmount: 'the amount as shown (100 bits, $4.99)',
    placeholderCount: 'the number alone (months, gifts, viewers)',
    placeholderMessage: 'their chat message, if any',
    imageLabel: 'Image or GIF',
    imagePreviewAlt: 'Current alert image',
    soundLabel: 'Sound',
    urlPlaceholder: 'https://...',
    clear: 'Remove',
    upload: 'Upload file',
    uploading: 'Uploading {percent}%',
    uploadType: 'This file type is not supported.',
    uploadSize: 'Files can be at most 10 MB.',
    uploadFailed: 'The upload failed. Try again.',
    durationLabel: 'Duration (seconds)',
    volumeLabel: 'Volume',
    gifSearchLabel: 'Search GIFs',
    gifSearchPlaceholder: 'Search KLIPY',
    gifSearch: 'Search',
    gifSearching: 'Searching...',
    gifSearchUnavailable:
      'GIF search is unavailable right now. Paste a URL or upload a file instead.',
    gifSearchEmpty: 'No GIFs found.',
    gifPoweredBy: 'Powered by KLIPY',
    gifSelect: 'Use GIF: {title}',
    gifUntitled: 'untitled',
    errorTemplate: 'Keep the text to 500 characters or fewer.',
    errorUrl: 'Use a full http(s) URL.',
    errorDuration: 'Pick between 1 and 60 seconds.',
    errorCustomCode: 'Each custom code field can be at most 64 KB.',
    customHeading: 'Custom code',
    customBody:
      'Write your own HTML, CSS and JavaScript for this alert. It runs in an isolated sandbox on your overlay. Call onAlert(callback) to react to each alert; elements with data-alert-text get the alert text.',
    customHtmlLabel: 'HTML',
    customCssLabel: 'CSS',
    customJsLabel: 'JavaScript',
    uploadLocked: 'Uploading your own files is a Premium feature.',
    save: 'Save alerts',
    saving: 'Saving...',
    saved: 'Alerts saved',
    saveFailed: 'Could not save the alerts: {reason}',
    unsaved: 'Unsaved changes',
    fixErrors: 'Fix the highlighted fields first.',
    allEvents: 'All events (default style)',
    allEventsHint:
      'Applies to every event. Pick an event to give it its own text, image or sound; whatever it leaves empty comes from here.',
    allEnabledLabel: 'Show alerts',
    inheritsHint: 'Uses the All events style. Changes here apply to this event only.',
    inheritsPlaceholder: 'Empty: All events style',
    customizedMark: 'own style',
    saveAndTest: 'Save and send test alert',
  },
  // Event type names (shared/alerts eventDefs) for the alert pickers.
  alertEventTypes: {
    subscription: 'Subscription',
    resubscription: 'Resubscription',
    gift_subscription: 'Gifted sub',
    mystery_gift: 'Mystery gift subs',
    bits: 'Bits',
    raid: 'Raid',
    follow: 'Follow',
    channel_points: 'Channel points redemption',
    charity_donation: 'Charity donation',
    super_chat: 'Super Chat',
    super_sticker: 'Super Sticker',
    new_sponsor: 'New member',
    member_milestone: 'Member milestone',
    membership_gift: 'Gifted memberships',
    subscriber: 'YouTube subscriber',
    gift: 'TikTok gift',
    share: 'TikTok share',
    tiktok_subscription: 'TikTok subscription',
    tiktok_follow: 'TikTok follow',
    power_up: 'Power-up',
    gift_received: 'Received gift membership',
    kick_subscription: 'Kick subscription',
    kick_gift_subscription: 'Kick gifted subs',
    kick_host: 'Kick host',
    kick_kicks: 'KICKs gift',
    kick_follow: 'Kick follow',
    chat_command: 'Chat command',
  },
  // Injecting a fake chat message so a streamer can see their overlay react.
  testing: {
    platformLabel: 'Platform',
    displayNameLabel: 'Display Name',
    usernameLabel: 'Username',
    avatarUrlLabel: 'Avatar URL',
    avatarUrlPlaceholder: 'https://...',
    nameColorLabel: 'Name Color',
    messageLabel: 'Message',
    messagePlaceholder: 'Type something fun...',
    injectMessage: 'Inject Message',
    // The emoji is part of the label as it renders, so it stays in the string.
    sampleChat: '\u{1F4AC} Sample Chat',
    sampleEvents: '\u2B50 Sample Events',
  },
  // Resetting the overlay ID, which revokes every OBS URL pointing at it.
  dangerZone: {
    explainer:
      'Reset your overlay ID to revoke any leaked OBS URLs. A new overlay with the same configuration will be created and you will be redirected to it. The old overlay and its URL will be permanently deleted.',
    resetOverlayId: 'Reset Overlay ID',
    resetting: 'Resetting\u2026',
    confirmTitle: 'Reset Overlay ID?',
    confirmBody:
      'This will create a new overlay with a fresh ID and permanently delete this one. Any existing OBS URLs will stop working — update your browser source after the reset.',
    cancel: 'Cancel',
    confirmReset: 'Reset ID',
  },
  // The Messages section: how many messages show, how long they last, which
  // edge the feed grows from, how they animate in and which emote sets apply.
  messages: {
    // {value} is rendered in a coloured <span>, so the label stays one sentence.
    maxMessagesLabel: 'Max Messages: {value}',
    messageDurationLabel: 'Message Duration: {value}',
    // The unit is inside the same emphasised span as the number.
    durationSeconds: '{seconds}s',
    disableFade: 'Disable Message Fade Out',
    disableFadeHint: 'Messages stay visible until max is reached',
    invertOrder: 'Invert Message Order',
    invertOrderHint:
      'Reverses the reading order so the newest message is listed first. This is the order only — use Feed Anchor to move the feed to the other edge.',
    feedAnchorLabel: 'Feed Anchor',
    feedAnchorTop: 'Top edge — feed grows downward',
    feedAnchorBottom: 'Bottom edge — feed grows upward',
    feedAnchorHint:
      'Which edge of the overlay the feed sits on when it is not full. Anchor it to the bottom and each new message pushes the older ones up.',
    showAutoModHolds: 'Show Twitch AutoMod holds in chat',
    showAutoModHoldsHint:
      'Held messages appear inline in the chat feed with an approve and a deny button. Only you see them — you must be signed in as the overlay owner, and viewers and anonymous OBS sources never do. Twitch only, and it needs the moderation log enabled in the Monitor view.',
    entryAnimationLabel: 'Entry Animation',
    entryAnimationHint: 'How new messages appear on the overlay',
    animationDefault: 'Fade + slide up (default)',
    animationNone: 'None (appear instantly)',
    animationFlyLeft: 'Fly in from left',
    animationFlyRight: 'Fly in from right',
    animationFlySpring: 'Fly in with overshoot',
    animationPop: 'Pop in',
    animationBounce: 'Bounce up',
    animationFlip: 'Flip in',
    animationSwoosh: 'Swoosh',
    animationSoftFocus: 'Soft focus',
    emoteProvidersLabel: 'Emote Providers',
    // Third-party product names. Not translated, but held here so no render site
    // carries a literal and a language that transliterates names has somewhere
    // to do it.
    seventv: '7TV',
    betterttv: 'BetterTTV',
    frankerfacez: 'FrankerFaceZ',
    seventvOverrideLabel: '7TV Emote Set',
    seventvOverrideHint:
      'Optional. Paste a 7TV emote-set ID, an emote-set URL, or your 7TV profile URL to attach those emotes to this overlay regardless of which platforms you stream on.',
    // The trailing space separates this label from the set name beside it.
    seventvCurrentlyActive: 'Currently active: ',
    seventvQuotedName: '"{name}"',
    seventvEmoteCount: ' ({count} emotes)',
    seventvRemove: 'Remove',
    seventvRemoving: 'Removing\u2026',
    seventvRemoved: '7TV emote set removed',
    seventvRemoveFailed: 'Failed to remove 7TV emote set',
    seventvReplacePlaceholder: 'Paste a new ID/URL to replace\u2026',
    seventvUrlPlaceholder: 'https://7tv.app/users/...',
    seventvVerify: 'Verify',
    seventvChecking: 'Checking\u2026',
    seventvResolveFailed: 'Could not resolve 7TV reference',
    // Four whole sentences rather than one built from optional fragments. The
    // name and count are each optional at the call site, so all four
    // combinations are reachable and each is a sentence a translator can order.
    seventvResolved: 'Resolved — click Save Configuration to apply.',
    seventvResolvedNamed: 'Resolved to "{name}" — click Save Configuration to apply.',
    seventvResolvedCounted: 'Resolved ({count} emotes) — click Save Configuration to apply.',
    seventvResolvedNamedCounted:
      'Resolved to "{name}" ({count} emotes) — click Save Configuration to apply.',
  },
  // The Custom CSS section: the theme-linkage pills, the Monaco editor and the
  // problem summary the CSS language service feeds.
  customCss: {
    heading: 'Custom CSS',
    usingTheme: 'Using “{theme}” theme · auto-updates',
    noThemeApplied: 'No theme applied',
    customPill: 'Custom CSS',
    forkedPill: 'Full copy saved — theme updates paused',
    layeredPill: 'Customized — untouched theme rules still auto-update',
    resetToTheme: 'Reset to theme',
    clear: 'Clear',
    explainer:
      'Edit the CSS below — the preview updates as you type. Only your changes are saved, so fixes we ship to the theme still reach the rules you didn’t touch. Deleting theme rules can’t be layered, so it stores a full copy and pauses theme updates for this overlay; “Reset to theme” re-links it.',
    editorPlaceholder: '/* Enter your custom CSS here */',
    noProblems: '✓ No CSS problems detected.',
    // Singular and plural are separate keys rather than a stem plus an appended
    // 's': that rule is English-specific.
    errorCountOne: '{count} error',
    errorCountMany: '{count} errors',
    warningCountOne: '{count} warning',
    warningCountMany: '{count} warnings',
    problemsSeparator: ' · ',
    // {counts} is the joined error and warning phrases.
    problemsAdvice:
      '{counts} — invalid rules are ignored by the browser, so fix these for your styles to take effect. Incomplete rules aren’t previewed.',
    issueLine: 'L{line}:',
    moreIssues: '…and {count} more',
    // {docsLink} is rendered as a link to the theme docs on GitHub.
    inspiration: 'Need inspiration? Explore {docsLink}.',
    themeDocsLink: 'theme docs',
  },
  // The credit-roll settings page: which events count, how the leaderboards are
  // ranked and displayed, Twitch clips, and its own custom CSS editor.
  credits: {
    loadingEditor: 'Loading editor...',
    notFound: 'Overlay not found',
    returnToDashboard: 'Return to Dashboard',
    backToOverlay: 'Back to Overlay',
    heading: 'Credit Roll Settings',
    intro:
      'Configure end-of-stream credits to showcase viewers who supported your stream with subs, donations, raids, and more.',
    copyObsUrl: 'Copy Credits OBS URL',
    copiedObsUrl: 'Copied!',
    obsUrlHint: 'Add this URL as a Browser Source in OBS to display credits at end of stream',
    enableHeading: 'Enable Credit Roll',
    enableHint: 'Show end-of-stream credits with leaderboards and highlights',
    eventTypesHeading: 'Event Types to Include',
    eventTypesHint: 'Select which types of events should appear in the credit roll leaderboards',
    eventSubs: 'Subscriptions',
    eventResubs: 'Resubscriptions',
    eventGiftSubs: 'Gift Subs',
    eventBits: 'Bits/Cheers',
    eventRaids: 'Raids',
    eventChannelPoints: 'Channel Points',
    eventSuperChats: 'Super Chats',
    eventMemberships: 'Memberships',
    eventFollows: 'Follows',
    eventTreasureChests: 'Coin Chests',
    eventShares: 'Shares',
    eventLikes: 'Likes',
    leaderboardHeading: 'Leaderboard Settings',
    topNLabel: 'Top N Users per Category',
    topNHint: 'Show top 1-50 users in each leaderboard category',
    sortByLabel: 'Sort By',
    sortByTotalValue: 'Total Value (monetary amount)',
    sortByCount: 'Count (number of events)',
    displayHeading: 'Display Settings',
    themeLabel: 'Theme',
    themeClassic: 'Classic',
    themeCinematic: 'Cinematic',
    themeModern: 'Modern',
    scrollSpeedLabel: 'Scroll Speed (pixels per second, 1-100)',
    // Shared by the scroll-speed and opacity sliders.
    currentValue: 'Current: {value}',
    restartDelayLabel: 'Pause Before Restart (seconds)',
    restartDelayHint:
      'How long the end of the roll stays on screen before it starts over (0-3600 seconds).',
    opacityLabel: 'Background Opacity (0-1)',
    opacityHint:
      'With clips on, this only dims the clip behind the roll, to half brightness at most, so the clip always stays visible.',
    textsHeading: 'Text',
    textsHint:
      'Write the roll in your own words and in any language. An empty field keeps the default shown above it. Words in braces, like {date}, are filled in on stream.',
    textsReset: 'Reset all text',
    textGroupHeader: 'Header',
    textGroupCategories: 'Leaderboard titles',
    textGroupValues: 'Leaderboard totals',
    textGroupDurationWords: 'Duration words',
    textGroupClips: 'Clips',
    textGroupFooter: 'Closing',
    textPlaceholders: 'Placeholders: {list}',
    sizesHeading: 'Text size',
    sizesHint: 'Each size is a percentage of the default.',
    sizesReset: 'Reset sizes',
    sizeHeading: 'Heading',
    sizeSubheading: 'Subheading',
    sizeSession: 'Session and duration',
    sizeCategory: 'Leaderboard titles',
    sizeEntry: 'Names and totals',
    sizeFooter: 'Closing',
    sizeNowPlaying: 'Now playing',
    previewNote:
      'The preview shows sample supporters and updates as you edit. Clips play only on stream.',
    clipsHeading: 'Twitch Clips',
    clipsHint: 'Show clips during credit roll',
    maxClipsLabel: 'Maximum Clips',
    fallbackDaysLabel: 'Fallback Days',
    fallbackDaysHint: 'If no clips from this stream, show clips from last N days',
    muteClipsLabel: 'Mute Clips Audio',
    muteClipsHint:
      'Turn off to play clip audio in OBS. A normal browser tab still plays clips muted.',
    cssHeading: 'Custom CSS Editor',
    cssEnable: 'Enable Custom CSS',
    cssBrowseThemes: 'Browse Themes',
    cssReset: 'Reset',
    cssEditorPlaceholder: '/* Enter your custom CSS for credit roll */',
    // {docsLink} is rendered as a link to the credit-roll theme docs.
    cssHint:
      'Customize your credit roll appearance with CSS. Browse themes or write your own styles. See {docsLink} for examples and CSS selectors.',
    cssDocsLink: 'credit roll theme docs',
    save: 'Save Settings',
    saving: 'Saving...',
    cancel: 'Cancel',
  },
  // Sample copy the credit-roll theme preview renders so a streamer can see a
  // theme applied to something. It mirrors the real credits overlay.
  creditRollPreview: {
    heading: '🎬 Stream Credits',
    subheading: 'Thank you for your support!',
    leaderboardHeading: 'Top Subscribers',
    footerHeading: 'Thank you! ❤️',
    footerBody: 'See you next stream!',
  },
  // The /overlays/[id]/events page: which platform events reach the overlay.
  // Distinct from `events` above, which is the appearance group that sizes them.
  //
  // Each toggle's label and description are keyed by the EventSettings field it
  // writes, with the enable_ prefix dropped and the rest camel-cased, so the
  // render site's tables carry a key stem instead of copy.
  eventSettings: {
    back: 'Back to Overlay',
    heading: 'Event Display Settings',
    subheading: 'Control which platform events appear on your overlay.',
    loadFailed: 'Failed to load event settings',
    save: 'Save Settings',
    saving: 'Saving…',
    cancel: 'Cancel',
    // The four platform tabs read common.platforms.*; only this one is local.
    tabGlobal: 'Global',
    systemEventsHeading: 'System Events',
    tokenWarningsLabel: 'Token Warnings',
    tokenWarningsDescription:
      'Display OAuth authentication errors on overlay (requires token-refresh-service)',
    displaySettingsHeading: 'Display Settings',
    durationMultiplierLabel: 'Event Duration Multiplier',
    durationMultiplierDescription:
      'Multiply all event display durations (0.5 = half time, 2.0 = double time)',
    tiersHeading: 'About event tiers',
    // {tier} is emphasised at the render site. Each bullet stays one sentence:
    // the em dash is mid-clause, not a join between two independent fragments.
    tierHigh: '• {tier} — subs, large donations, raids: 30+ seconds',
    tierHighName: 'High-value',
    tierMedium: '• {tier} — follows, small gifts: 15 seconds',
    tierMediumName: 'Medium-value',
    tierLow: '• {tier} — likes, shares: 5–10 seconds',
    tierLowName: 'Low-value',
    // The two class names are protocol, so they arrive as placeholders.
    tierStyling: '• Style with CSS classes: {tierClass}, {typeClass}',
    twitchSubsLabel: 'Subscriptions',
    twitchSubsDescription: 'New subscriptions and resubscriptions',
    twitchResubsLabel: 'Resubscriptions',
    twitchResubsDescription: 'Monthly resubscription notices with streak information',
    twitchGiftSubsLabel: 'Gift Subscriptions',
    twitchGiftSubsDescription: 'Gift subs and mystery gift bombs',
    twitchBitsLabel: 'Bits / Cheers',
    twitchBitsDescription: 'Bits cheered in chat and Bits Power-ups, like On-Screen Celebrations',
    twitchRaidsLabel: 'Raids',
    twitchRaidsDescription: 'Incoming raids from other channels',
    twitchChannelPointsLabel: 'Channel Points',
    twitchChannelPointsDescription: 'Channel point reward redemptions (requires EventSub service)',
    twitchFollowsLabel: 'Follows',
    twitchFollowsDescription: 'New channel followers (requires EventSub service)',
    twitchWatchStreaksLabel: 'Watch Streaks',
    twitchWatchStreaksDescription:
      "Returning viewers' watch-streak milestones. Turning this off hides the milestone only — their chat message still shows",
    twitchChannelPointsNameLabel: 'Channel Points Name',
    twitchChannelPointsNameDescription:
      'What you call your channel points, shown on redemptions and in the credit roll. Twitch does not share this name, so enter it here. Leave empty for "points"',
    twitchChannelPointsNamePlaceholder: 'points',
    youtubeSuperChatLabel: 'Super Chat',
    youtubeSuperChatDescription: 'Paid Super Chat messages',
    youtubeSuperStickerLabel: 'Super Stickers',
    youtubeSuperStickerDescription: 'Paid Super Sticker purchases',
    youtubeMembersLabel: 'New Members',
    youtubeMembersDescription: 'New channel memberships',
    youtubeMemberMilestonesLabel: 'Member Milestones',
    youtubeMemberMilestonesDescription: 'Membership anniversary celebrations',
    youtubeMemberGiftsLabel: 'Membership Gifts',
    youtubeMemberGiftsDescription: 'Gifted memberships',
    youtubeSubscribersLabel: 'Subscribers',
    youtubeSubscribersDescription:
      'New public channel subscribers (private subscriptions do not trigger an alert)',
    kickSubsLabel: 'Subscriptions',
    kickSubsDescription: 'Kick channel subscriptions',
    // The render site spelled the ampersand &amp;; a catalog string is not HTML.
    kickGiftsLabel: 'Gifted subs & KICKs',
    kickGiftsDescription: 'Gifted subscriptions and KICKs gifts',
    kickHostsLabel: 'Hosts',
    kickHostsDescription: 'Another Kick channel hosts yours',
    kickFollowsLabel: 'Follows',
    kickFollowsDescription: 'New followers of the Kick channel',
    kickCaveat:
      "Subscriptions, gifted subs and hosts come from the feed kick.com itself uses, which Kick does not document and can change without notice. Follows and KICKs gifts come from Kick's official API.",
    tiktokLikesLabel: 'Likes',
    tiktokLikesDescription: 'Likes sent during stream (aggregated)',
    tiktokGiftsLabel: 'Gifts',
    tiktokGiftsDescription: 'Virtual gifts sent with diamond values',
    tiktokFollowsLabel: 'Follows',
    tiktokFollowsDescription: 'New followers during stream',
    tiktokSharesLabel: 'Shares',
    tiktokSharesDescription: 'Stream shares to other platforms',
    tiktokTreasureChestsLabel: 'Coin Chests',
    // The "best effort" caveat is load bearing — see the comment on the toggle
    // at the render site for what has and has not been observed.
    tiktokTreasureChestsDescription:
      'Treasure boxes of coins dropped by viewers. Best effort: TikTok does not reliably send these to third-party tools, so they may not appear.',
    tiktokSubscriptionsLabel: 'Subscriptions',
    tiktokSubscriptionsDescription:
      'TikTok LIVE subscriptions, with how long the subscriber has been subscribed',
    tiktokSuperFansLabel: 'Super Fans',
    tiktokSuperFansDescription: 'Viewers becoming a Super Fan and Super Fan chests of coins',
    tiktokQuestionsLabel: 'Questions',
    tiktokQuestionsDescription: 'Questions asked in the LIVE Q&A board',
    advancedHeading: 'Advanced',
    likeWindowLabel: 'Like Aggregation Window (seconds)',
    likeWindowDescription: 'Likes are collected in this window to prevent spam',
  },
  // /overlays/new: the create form.
  create: {
    heading: 'Create Overlay',
    body: 'Give your overlay a name. You can add chat sources after creation.',
    nameLabel: 'Overlay Name',
    namePlaceholder: 'e.g. Main Stream, TikTok Only',
    nameRequired: 'Overlay name is required',
    // The kind picker, shared by this form and the onboarding create dialog.
    kindLabel: 'Overlay Type',
    cancel: 'Cancel',
    submit: 'Create Overlay',
    submitting: 'Creating…',
  },
  // Per-kind picker descriptions, keyed by the overlay_type wire value so the
  // picker looks them up from the row it is already iterating. Sits beside
  // `create`, not inside it, because the catalog caps keys at three levels
  // (I18N.md) and these are rendered by two surfaces, not just /overlays/new.
  createKindDescriptions: {
    chat: 'Your live chat from every connected platform.',
    alerts: 'On-stream alerts for subs, bits, raids and more.',
    goal: 'A progress bar toward a follower, subscriber, bits or Super Chat goal.',
    list: 'Your top supporters ranked by bits, gifts or Super Chats.',
  },
  // /overlays/[id]/preview/embed. Chat message content is never copy — only the
  // chrome around it, which here is one empty state.
  embedPreview: {
    // Three full stops, not an ellipsis: transcribed as the render site had it.
    waitingHeading: 'Waiting for messages...',
    waitingBody: 'Messages will appear here when chat is active',
  },
  // Toasts raised from the editor routes.
  toasts: {
    // The name is quoted in the original, U+0022 either side.
    created: '"{name}" created',
    createFailed: 'Failed to create overlay',
    eventSettingsSaved: 'Event settings saved',
    eventSettingsSaveFailed: 'Failed to save event settings',
    streamSelectionSaved: 'Stream selection saved',
    streamSelectionSaveFailed: 'Failed to save stream selection',
    streamLinkSaved: 'Stream link saved',
    streamLinkCleared: 'Stream link cleared',
    officialApiEnabled: 'Official YouTube API switched on',
    officialApiDisabled: 'Official YouTube API switched off',
    verticalCompanionSaved: 'Vertical stream setting saved',
    relaySaved: 'Relay settings saved',
    relaySaveFailed: 'Failed to save relay settings',
    engagementSaved: 'Engagement settings saved',
    facebookSourceAdded: 'Facebook source added',
    facebookSourceAddFailed: 'Could not connect Facebook',
    instagramSourceAdded: 'Instagram source added',
    instagramSourceAddFailed: 'Could not connect Instagram',
    engagementSaveFailed: 'Failed to save engagement settings',
    twitchConsentFailed: 'Could not start Twitch consent. Please try again.',
    discordSourceAdded: 'Discord source added',
    discordSourceAddFailed: 'Failed to add Discord source',
    // Raised by three handlers -- the OAuth short-circuit, the manual channel-ID
    // form and the add-source callback -- with a different body each time.
    sourceAdded: 'Source added',
    oauthConnectFailed: 'Could not connect',
    tiktokSourceAdded: 'TikTok source added',
    tiktokSourceAddFailed: 'Failed to add TikTok source',
    tiktokSourceAddFailedBody: 'Check the username and try again.',
    manualSourceAddFailed: 'Failed to add source',
    manualSourceAddFailedBody: 'Verify the channel ID and try again.',
    // The platform name arrives in the ?source_added= query param.
    oauthSourceAddedBody: 'Successfully added {platform} source!',
    youtubePermissionRequired: 'YouTube permission required',
    youtubePermissionRequiredBody:
      'To add your YouTube channel, you must allow All-Chat to see your YouTube account. Please try again and approve the YouTube permission on the Google screen.',
    youtubeNoChannel: 'No YouTube channel found',
    youtubeNoChannelBody:
      'We could not find a YouTube channel on that Google account. Make sure the account has a YouTube channel, then try again.',
    // Same words as manualSourceAddFailed but a separate failure with its own
    // body, so a language that varies the phrasing by cause can say so.
    oauthSourceAddFailed: 'Failed to add source',
    sourceRemoved: 'Source removed',
    sourceRemoveFailed: 'Failed to remove source',
    twitchChatConnected: 'Twitch chat connected',
    twitchChatReconnectFailed: 'Could not reconnect Twitch chat',
    sharedOverlayAdded: 'Shared overlay added',
    sharedOverlayAddedBody: "Added {sender}'s overlay",
    sharedOverlayAddFailed: 'Failed to add shared overlay',
    shareRevoked: 'Share revoked',
    shareRevokedBody: 'Your share with {revoker} was revoked',
    // Stands in for the revoker when the socket envelope omits the username.
    shareRevokedUnknownRevoker: 'someone',
    shareRequestSent: 'Share request sent to {username}',
    shareRequestFailed: 'Failed to send share request',
    cloned: 'Overlay cloned',
    cloneFailed: 'Failed to clone overlay',
    renameFailed: 'Failed to rename overlay',
    // U+2014 em dash, U+2026 ellipsis.
    overlayIdReset: 'Overlay ID reset \u2014 redirecting\u2026',
    overlayIdResetFailed: 'Failed to reset overlay ID',
    mockMessageFailed: 'Failed to send mock message',
    extensionOverlaySet: 'Extension overlay set',
    extensionOverlaySetBody: 'This overlay will be shown in the browser extension.',
    extensionOverlayUnset: 'Extension overlay deactivated',
    extensionOverlayUpdateFailed: 'Failed to update overlay',
  },
} as const
