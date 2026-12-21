# Changelog

## 0.6.0

- Achievements: 25 badges for stretches, streaks, variety, drinks, posture checks and the time of day. A card tells you when finishing it unlocks one, and the new Achievements page in Settings shows what you have and how far off the rest are. Your existing history is credited quietly the first time.

## 0.5.2

- Scap squeezes: the arms now hang relaxed, then the shoulder blades squeeze, to match the steps.

## 0.5.1

- An update now pops up as a character card with Update now and Snooze (4 hours). It waits while paused, in quiet hours or on a call.
- The intro card offers every focus area, not just neck and hips.
- Settings lists the exercises under their body area.
- Clearer wording on the intro card, and "While Claude Code works" is marked as only for Claude Code users.

## 0.5.0

- New focus areas, six exercises each: Tight shoulders, Stiff back, Sore wrists, Tired eyes and Heavy legs, alongside Tech neck and Tight hips. Pick one in Settings or in the setup wizard to target it.
- 29 new desk exercises, each animated for all five characters: prayer stretch, wrist flexor stretch, wrist circles, finger spreads, shake it out, forearm twists, shoulder rolls, cross-body and triceps stretches, arm circles, seated twist, overhead side reach, seated cat-cow, forward fold, self-hug, 20-20-20 eye rest, eye circles, palming, slow blinks, near and far focus, temple massage, desk squats, quad and hamstring stretches, marching, ankle circles, hip circles, standing figure four and hip hinges.


## 0.4.4

- Fix blank setup window on some graphics drivers

## 0.4.3

- Queue cards asked for while another is up

## 0.4.2

- Never open two settings windows: clear a stray one first

## 0.4.1

- Close the settings window when Noodle quits for an update

## 0.4.0

- New Drink and Posture reminders. Each has its own switch and interval under Settings, and the setup wizard has a new “Drink and posture” step. Both are off until you turn them on.
- Every character has a matching drink and sit-tall figure, and the card counts your drinks and posture checks for the day.
- The character pickers show names as “Sammy” with “Spaghetti” underneath, as in the original.

## 0.3.2

- Stop tracking build outputs
- Add release script, changelog release notes

## 0.3.1

- The stretch card no longer shows the browser's title bar or the pale margin around it. The browser window now sits inside a small frameless window cut to the card's shape, and the card's slide-out, fade and resize animations move that frame so nothing is left behind.
- Cards open much faster: the page is laid out as soon as the window exists, and the early browser window is moved out of sight the moment it appears.
- The installer opens on an "Update Noodle" page when Noodle is already installed: one click to update and keep every setting, or "Change settings first" for the full wizard.
- New option, Settings > General > Speed > "Instant stretch pop-ups": keeps the card's browser running in the background so cards appear straight away (uses roughly 150 to 300 MB of memory). Off by default.
- Uninstalling no longer flashes a console window.
- The installer, updater and settings windows no longer flash a blank window before they appear.
- Optional diagnostics: create an empty file called `debugshot` in the Noodle data folder and each card saves `card-shot.bmp` and its window styles to the log.

## 0.3.0

- Themed setup wizard, a settings window for everything, and update checking from GitHub releases.
