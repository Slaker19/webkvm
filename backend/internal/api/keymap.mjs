// Keyboard layouts for the noVNC consoles.
//
// noVNC sends the position of each key, and the guest turns it into a character
// with its own layout. When that is not the layout of the user's keyboard, the
// symbols come out wrong. Here each character is sent as the keys that type it
// in the layout of the guest.
//
// backend/internal/api/keymap.mjs is a copy of this file, for the /console page.

/** The keys that write characters, in the order of the strings below. */
const CODES = [
  'Backquote',
  ...[...'1234567890'].map((d) => 'Digit' + d),
  'Minus',
  'Equal',
  ...[...'QWERTYUIOP'].map((c) => 'Key' + c),
  'BracketLeft',
  'BracketRight',
  ...[...'ASDFGHJKL'].map((c) => 'Key' + c),
  'Semicolon',
  'Quote',
  'Backslash',
  'IntlBackslash',
  ...[...'ZXCVBNM'].map((c) => 'Key' + c),
  'Comma',
  'Period',
  'Slash',
  'IntlRo',
];

// From the XKB data of Linux. levels: alone, with Shift, with AltGr; a space is
// a key without a character of its own. dead: accents that wait for the next key.
const LAYOUTS = {
  es: {
    levels: [
      "º1234567890'¡qwertyuiop +asdfghjklñ ç<zxcvbnm,.- ",
      'ª!"·$%&/()=?¿QWERTYUIOP *ASDFGHJKLÑ Ç>ZXCVBNM;:_ ',
      '\\|@#~½¬{[]}\\ @ €¶    øþ[]æßð       {}|«»¢   µ    ',
    ],
    dead: {
      '`': ['BracketLeft', 0],
      '^': ['BracketLeft', 1],
      '´': ['Quote', 0],
      '¨': ['Quote', 1],
    },
  },
  latam: {
    levels: [
      "|1234567890'¿qwertyuiop +asdfghjklñ{}<zxcvbnm,.- ",
      '°!"#$%&/()=?¡QWERTYUIOP *ASDFGHJKLÑ[]>ZXCVBNM;:_ ',
      '¬ @·~½¬{[]}\\ @ €¶    øþ ~æßð      ~  \\«»¢   µ ·  ',
    ],
    dead: {
      '´': ['BracketLeft', 0],
      '¨': ['BracketLeft', 1],
      '^': ['Quote', 2],
      '`': ['Backslash', 2],
    },
  },
  us: {
    levels: [
      "`1234567890-=qwertyuiop[]asdfghjkl;'\\ zxcvbnm,./ ",
      '~!@#$%^&*()_+QWERTYUIOP{}ASDFGHJKL:"| ZXCVBNM<>? ',
      '                                                 ',
    ],
    dead: {},
  },
  gb: {
    levels: [
      "`1234567890-=qwertyuiop[]asdfghjkl;'#\\zxcvbnm,./ ",
      '¬!"£$%^&*()_+QWERTYUIOP{}ASDFGHJKL:@~|ZXCVBNM<>? ',
      '|¹²³€½¾{[]}\\ @  ¶    øþ  æßð          «»¢   µ ·  ',
    ],
    dead: { '¨': ['BracketLeft', 2], '´': ['Semicolon', 2] },
  },
  fr: {
    levels: [
      '²&é"\'(-è_çà)=azertyuiop $qsdfghjklmù*<wxcvbn,;:! ',
      '~1234567890°+AZERTYUIOP £QSDFGHJKLM%µ>WXCVBN?./§ ',
      '¬¹ #{[|`\\^@]}æ«€¶    øþ ¤@ßð      µ  | »¢     ·  ',
    ],
    dead: { '¨': ['BracketLeft', 1], '´': ['KeyM', 2] },
  },
  de: {
    levels: [
      ' 1234567890ß qwertzuiopü+asdfghjklöä#<yxcvbnm,.- ',
      '°!"§$%&/()=? QWERTZUIOPÜ*ASDFGHJKLÖÄ\'>YXCVBNM;:_ ',
      ' ¹²³¼½¬{[]}\\ @ €¶    øþ ~æ ð         |»«¢   µ·   ',
    ],
    dead: { '^': ['Backquote', 0], '´': ['Equal', 0], '`': ['Equal', 1], '¨': ['BracketLeft', 2] },
  },
  it: {
    levels: [
      "\\1234567890'ìqwertyuiopè+asdfghjklòàù<zxcvbnm,.- ",
      '|!"£$%&/()=?^QWERTYUIOPé*ASDFGHJKLç°§>ZXCVBNM;:_ ',
      '¬¹²³¼½¬{[]}`~@ €¶    øþ[]æßð      @# ««»¢  ñµ ·  ',
    ],
    dead: { '´': ['Comma', 2] },
  },
  pt: {
    levels: [
      "\\1234567890'«qwertyuiop+ asdfghjklçº <zxcvbnm,.- ",
      '|!"#$%&/()=?»QWERTYUIOP* ASDFGHJKLÇª >ZXCVBNM;:_ ',
      '¬¹@£§½¬{[]}  @ €¶    øþ  æßð            ¢   µ ·  ',
    ],
    dead: {
      '¨': ['BracketLeft', 2],
      '´': ['BracketRight', 0],
      '`': ['BracketRight', 1],
      '~': ['Backslash', 0],
      '^': ['Backslash', 1],
    },
  },
  br: {
    levels: [
      "'1234567890-=qwertyuiop [asdfghjklç ]\\zxcvbnm,.;/",
      '"!@#$% &*()_+QWERTYUIOP {ASDFGHJKLÇ }|ZXCVBNM<>:?',
      '¬¹²³£¢¬{[]}\\§/?°®    øþ ªæßð        º «»©   µ · °',
    ],
    dead: {
      '¨': ['Digit6', 1],
      '´': ['BracketLeft', 0],
      '`': ['BracketLeft', 1],
      '~': ['Quote', 0],
      '^': ['Quote', 1],
    },
  },
};

/** Layouts to choose from, with the name each one has in its own language. */
export const CONSOLE_KEYBOARDS = [
  { id: 'es', name: 'Español (España)' },
  { id: 'latam', name: 'Español (Latinoamérica)' },
  { id: 'us', name: 'English (US)' },
  { id: 'gb', name: 'English (UK)' },
  { id: 'fr', name: 'Français (AZERTY)' },
  { id: 'de', name: 'Deutsch (QWERTZ)' },
  { id: 'it', name: 'Italiano' },
  { id: 'pt', name: 'Português (Portugal)' },
  { id: 'br', name: 'Português (Brasil, ABNT2)' },
];

const SHIFT = [0xffe1, 'ShiftLeft'];
const ALTGR = [0xfe03, 'AltRight'];
const SPACE = [0x20, 'Space'];

const tables = {};

/** Character -> { code, shift, altgr, dead } in a layout. */
function tableOf(id) {
  if (!Object.hasOwn(LAYOUTS, id)) return null;
  if (tables[id]) return tables[id];
  const { levels, dead } = LAYOUTS[id];
  const chars = new Map();
  const deadCodes = new Set();
  levels.forEach((row, level) => {
    [...row].forEach((ch, i) => {
      if (ch !== ' ' && !chars.has(ch))
        chars.set(ch, { code: CODES[i], shift: level === 1, altgr: level === 2, dead: false });
    });
  });
  for (const [ch, [code, level]] of Object.entries(dead)) {
    chars.set(ch, { code, shift: level === 1, altgr: level === 2, dead: true });
    deadCodes.add(code);
  }
  return (tables[id] = { chars, deadCodes });
}

function charOf(keysym) {
  if ((keysym > 0x20 && keysym < 0x7f) || (keysym > 0xa0 && keysym < 0x100))
    return String.fromCharCode(keysym);
  if (keysym === 0x20ac) return '€';
  return '';
}

/**
 * Returns the handler of key events for a layout. send(keysym, code, down) is
 * what reaches the guest.
 */
export function createTranslator(id, send) {
  const table = tableOf(id);
  const shifts = new Map(); // physical Shift keys that the guest sees pressed
  const altgrs = new Set(); // AltGr waits: only some characters need it there
  const held = new Map(); // physical key -> key pressed in the guest, or null
  let afterDead = false;

  // Types one key with exactly these modifiers and leaves the rest as it was.
  function tap(key, shift, altgr) {
    const release = shift ? [] : [...shifts.entries()];
    const press = shift && shifts.size === 0;
    for (const [code, sym] of release) send(sym, code, false);
    if (press) send(...SHIFT, true);
    if (altgr) send(...ALTGR, true);
    send(...key, true);
    send(...key, false);
    if (altgr) send(...ALTGR, false);
    if (press) send(...SHIFT, false);
    for (const [code, sym] of release) send(sym, code, true);
  }

  function physical(keysym, code) {
    if (altgrs.size > 0) {
      held.set(code, null);
      tap([keysym, code], shifts.size > 0, true);
      return;
    }
    held.set(code, [keysym, code]);
    send(keysym, code, true);
  }

  function keyDown(keysym, code, capslock) {
    if (code === 'ShiftLeft' || code === 'ShiftRight') {
      shifts.set(code, keysym);
      send(keysym, code, true);
      return;
    }
    // A repetition: the same key as the first time, whatever changed since.
    const again = held.get(code);
    if (again) {
      send(...again, true);
      return;
    }
    // ISO_Level3_Shift, and Mode_switch for the Option key of a Mac.
    if (keysym === 0xfe03 || keysym === 0xff7e) {
      altgrs.add(code);
      return;
    }
    if (!keysym && CODES.includes(code)) {
      // A dead key, but the browser does not tell which. If the guest has one in
      // the same place the accent is composed there; otherwise the browser gives
      // the composed character with the next key.
      if (table.deadCodes.has(code)) {
        afterDead = true;
        physical(keysym, code);
      } else {
        held.set(code, null);
      }
      return;
    }
    const writes = CODES.includes(code) || code === 'Space';
    if (afterDead && writes) {
      afterDead = false;
      physical(keysym, code);
      return;
    }
    const ch = writes ? charOf(keysym) : '';
    if (!ch) {
      physical(keysym, code);
      return;
    }
    // Without the accented letter, the plain one is better than another symbol.
    const key = table.chars.get(ch) || table.chars.get(ch.normalize('NFD')[0]);
    if (!key) {
      held.set(code, null);
      return;
    }
    // The guest has Caps Lock on too: there Shift means the opposite.
    const caps = capslock === true && !key.altgr && ch.toLowerCase() !== ch.toUpperCase();
    const shift = caps && isLetterKey(key) ? !key.shift : key.shift;
    if (shift === shifts.size > 0 && !key.altgr && !key.dead) {
      held.set(code, [keysym, key.code]);
      send(keysym, key.code, true);
      return;
    }
    // Modifiers go back at once, so the key cannot stay pressed in the guest.
    // The repetition of the browser types it again.
    held.set(code, null);
    tap([keysym, key.code], shift, key.altgr);
    if (key.dead) tap(SPACE, false, false);
  }

  // Keys such as the 2 of a French keyboard have a letter and a digit: the
  // guest does not apply Caps Lock to them as it does to a pair a/A.
  function isLetterKey(key) {
    const i = CODES.indexOf(key.code);
    const [plain, shifted] = LAYOUTS[id].levels.map((row) => [...row][i]);
    return plain.toUpperCase() === shifted && plain !== shifted;
  }

  function keyUp(keysym, code) {
    if (altgrs.delete(code)) return;
    if (shifts.delete(code)) {
      send(keysym, code, false);
      return;
    }
    const sent = held.get(code);
    held.delete(code);
    if (sent) send(...sent, false);
  }

  return (keysym, code, down, capslock = null) =>
    down ? keyDown(keysym, code, capslock) : keyUp(keysym, code);
}

/**
 * Makes a noVNC RFB object translate the physical keyboard to a layout. An
 * empty or unknown layout leaves the keys as they are. Returns true if it
 * translates. The virtual keyboard uses rfb.sendKey and does not pass here.
 */
export function applyConsoleKeyboard(rfb, id) {
  const keyboard = rfb?._keyboard;
  if (!keyboard || typeof rfb._handleKeyEvent !== 'function') return false;
  const original = (...args) => rfb._handleKeyEvent(...args);
  if (!tableOf(id)) {
    keyboard.onkeyevent = original;
    return false;
  }
  let locks = [null, null];
  const translate = createTranslator(id, (keysym, code, down) =>
    original(keysym, code, down, ...locks)
  );
  keyboard.onkeyevent = (keysym, code, down, numlock = null, capslock = null) => {
    locks = [numlock, capslock];
    translate(keysym, code, down, capslock);
  };
  return true;
}

const storageKey = (vmId) => 'webkvm.console.keyboard.' + vmId;

/** What this browser chose for one VM: null follows the profile of the user. */
export function vmConsoleKeyboard(vmId) {
  try {
    return localStorage.getItem(storageKey(vmId));
  } catch {
    return null;
  }
}

export function setVmConsoleKeyboard(vmId, id) {
  try {
    if (id === null) localStorage.removeItem(storageKey(vmId));
    else localStorage.setItem(storageKey(vmId), id);
  } catch {
    /* private mode: it lasts as long as the page */
  }
}
