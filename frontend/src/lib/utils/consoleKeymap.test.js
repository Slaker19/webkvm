import { describe, expect, it, vi } from 'vitest';
import { applyConsoleKeyboard, CONSOLE_KEYBOARDS, createTranslator } from './consoleKeymap.js';

// Plays key events and returns what the guest receives: +code down, -code up.
function play(layout, events) {
  const out = [];
  const handle = createTranslator(layout, (_sym, code, down) =>
    out.push((down ? '+' : '-') + code)
  );
  for (const [sym, code, down, caps] of events)
    handle(typeof sym === 'string' ? sym.charCodeAt(0) : sym, code, down, caps);
  return out.join(' ');
}
const press = (sym, code, caps) => [
  [sym, code, true, caps],
  [sym, code, false, caps],
];
const SHIFT = 0xffe1;
const ALTGR = 0xfe03;

describe('console keyboard', () => {
  it('sends the same keys when both keyboards have the same layout', () => {
    expect(play('es', press('ñ', 'Semicolon'))).toBe('+Semicolon -Semicolon');
    expect(
      play('es', [[SHIFT, 'ShiftLeft', true], ...press('/', 'Digit7'), [SHIFT, 'ShiftLeft', false]])
    ).toBe('+ShiftLeft +Digit7 -Digit7 -ShiftLeft');
    // An accent is composed in the guest.
    expect(play('es', [...press(null, 'Quote'), ...press('á', 'KeyA')])).toBe(
      '+Quote -Quote +KeyA -KeyA'
    );
  });

  it('types the symbols of a Spanish keyboard in a guest with a US layout', () => {
    expect(play('us', press('-', 'Slash'))).toBe('+Minus -Minus');
    // Shift+7 is "/", which has no Shift there.
    expect(
      play('us', [[SHIFT, 'ShiftLeft', true], ...press('/', 'Digit7'), [SHIFT, 'ShiftLeft', false]])
    ).toBe('+ShiftLeft -ShiftLeft +Slash -Slash +ShiftLeft -ShiftLeft');
    // AltGr+2 is "@", which is Shift+2 there: AltGr never reaches the guest.
    expect(
      play('us', [[ALTGR, 'AltRight', true], ...press('@', 'Digit2'), [ALTGR, 'AltRight', false]])
    ).toBe('+ShiftLeft +Digit2 -Digit2 -ShiftLeft');
    // The dead key alone types nothing; the composed letter loses the accent.
    expect(play('us', [...press(null, 'Quote'), ...press('á', 'KeyA')])).toBe('+KeyA -KeyA');
    // No key for it: better nothing than another symbol.
    expect(play('us', press('¿', 'Equal'))).toBe('');
  });

  it('types the symbols of a US keyboard in a guest with a Spanish layout', () => {
    expect(
      play('es', [[SHIFT, 'ShiftLeft', true], ...press('@', 'Digit2'), [SHIFT, 'ShiftLeft', false]])
    ).toBe('+ShiftLeft -ShiftLeft +AltRight +Digit2 -Digit2 -AltRight +ShiftLeft -ShiftLeft');
    // A dead key there needs a space.
    expect(play('es', press('`', 'Backquote'))).toBe('+BracketLeft -BracketLeft +Space -Space');
  });

  it('keeps shortcuts, special keys and Caps Lock', () => {
    expect(
      play('fr', [
        [0xffe3, 'ControlLeft', true],
        ...press('a', 'KeyA'),
        [0xffe3, 'ControlLeft', false],
      ])
    ).toBe('+ControlLeft +KeyQ -KeyQ -ControlLeft');
    expect(play('us', press(0xff0d, 'Enter'))).toBe('+Enter -Enter');
    expect(play('us', press(0xffb7, 'Numpad7'))).toBe('+Numpad7 -Numpad7');
    expect(play('us', press('A', 'KeyA', true))).toBe('+KeyA -KeyA');
  });

  it('leaves no key pressed, whatever the order of release', () => {
    const out = play('us', [
      [SHIFT, 'ShiftLeft', true],
      ['A'.charCodeAt(0), 'KeyA', true],
      [SHIFT, 'ShiftLeft', false],
      ['A'.charCodeAt(0), 'KeyA', false],
      [ALTGR, 'AltRight', true],
      ['#'.charCodeAt(0), 'Digit3', true],
      [ALTGR, 'AltRight', false],
      ['#'.charCodeAt(0), 'Digit3', false],
    ]).split(' ');
    const down = new Set();
    for (const e of out) {
      if (e[0] === '+') down.add(e.slice(1));
      else down.delete(e.slice(1));
    }
    expect([...down]).toEqual([]);
  });

  it('can type all of ASCII in every layout', () => {
    for (const { id } of CONSOLE_KEYBOARDS)
      for (let c = 0x21; c < 0x7f; c++)
        expect(play(id, press(c, 'KeyA')), `${id} ${String.fromCharCode(c)}`).not.toBe('');
  });

  it('hooks noVNC, and unhooks with an empty layout', () => {
    const rfb = { _keyboard: {}, _handleKeyEvent: vi.fn() };
    expect(applyConsoleKeyboard(rfb, 'us')).toBe(true);
    rfb._keyboard.onkeyevent(0x2d, 'Slash', true, false, false);
    expect(rfb._handleKeyEvent).toHaveBeenLastCalledWith(0x2d, 'Minus', true, false, false);
    expect(applyConsoleKeyboard(rfb, '')).toBe(false);
    rfb._keyboard.onkeyevent(0x2d, 'Slash', true, false, false);
    expect(rfb._handleKeyEvent).toHaveBeenLastCalledWith(0x2d, 'Slash', true, false, false);
    expect(applyConsoleKeyboard({}, 'us')).toBe(false);
  });
});
