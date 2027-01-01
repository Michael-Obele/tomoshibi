import { afterEach, beforeEach, describe, expect, test } from 'bun:test';
import { handleWallsPage } from '../../utils/page';

// happy-dom has no layout, so every element measures 0x0. Walls are visible
// overlays; give the fixtures a real box so the tests exercise the wall logic
// rather than the layout gap.
const originalRect = Element.prototype.getBoundingClientRect;

function stubRects() {
  Element.prototype.getBoundingClientRect = function () {
    return {
      x: 0, y: 0, top: 0, left: 0, right: 100, bottom: 20, width: 100, height: 20,
      toJSON: () => ({}),
    } as DOMRect;
  };
}

function spyClicks() {
  const clicks: Element[] = [];
  const onClick = (ev: Event) => {
    if (ev.target instanceof Element) clicks.push(ev.target);
  };
  document.addEventListener('click', onClick, true);
  return {
    clicks,
    restore: () => document.removeEventListener('click', onClick, true),
  };
}

beforeEach(() => {
  document.body.innerHTML = '';
  stubRects();
});

afterEach(() => {
  Element.prototype.getBoundingClientRect = originalRect;
});

describe('handleWallsPage', () => {
  test('cookie banner: clicks Accept all and reports accepted', () => {
    document.body.innerHTML = `
      <div id="cookie" role="dialog">
        <p>We use cookies to improve your experience.</p>
        <button id="accept" aria-label="Accept all">Accept all</button>
      </div>`;
    const banner = document.getElementById('cookie')!;
    const accept = document.getElementById('accept')!;
    let clicks = 0;
    accept.addEventListener('click', () => {
      clicks++;
      banner.dataset.accepted = '1';
      banner.remove();
    });
    const spy = spyClicks();
    try {
      const out = handleWallsPage();
      expect(out.cookie).toBe('accepted');
      expect(clicks).toBe(1);
      expect(spy.clicks).toContain(accept);
    } finally {
      spy.restore();
    }
  });

  test('age affirmation without data inputs: clicks I am 18+ and reports affirmed', () => {
    document.body.innerHTML = `
      <div id="age" role="dialog">
        <h2>Are you 18 or over?</h2>
        <button id="age-yes" aria-label="I am 18+">I am 18+</button>
      </div>`;
    const dialog = document.getElementById('age')!;
    const yes = document.getElementById('age-yes')!;
    let clicks = 0;
    yes.addEventListener('click', () => {
      clicks++;
      dialog.dataset.affirmed = '1';
      dialog.remove();
    });
    const spy = spyClicks();
    try {
      const out = handleWallsPage();
      expect(out.age).toBe('affirmed');
      expect(clicks).toBe(1);
      expect(spy.clicks).toContain(yes);
    } finally {
      spy.restore();
    }
  });

  test('age gate with date-of-birth inputs: needs data, affirm never clicked', () => {
    document.body.innerHTML = `
      <div id="age" role="dialog">
        <h2>Are you 18 or over?</h2>
        <label for="dob">Date of birth</label>
        <input id="dob" name="dob" type="date" />
        <button id="age-yes" aria-label="I am 18+">I am 18+</button>
      </div>`;
    const yes = document.getElementById('age-yes')!;
    const dob = document.getElementById('dob') as HTMLInputElement;
    let clicks = 0;
    yes.addEventListener('click', () => clicks++);
    const spy = spyClicks();
    try {
      const out = handleWallsPage();
      expect(out.age).toBe('needs-data');
      expect(clicks).toBe(0);
      expect(spy.clicks).not.toContain(yes);
      expect(dob.value).toBe('');
    } finally {
      spy.restore();
    }
  });

  test('login dialog with a guest path: clicks Continue as guest and reports dismissed', () => {
    document.body.innerHTML = `
      <div id="login" role="dialog">
        <h2>Sign in</h2>
        <button id="guest" aria-label="Continue as guest">Continue as guest</button>
      </div>`;
    const dialog = document.getElementById('login')!;
    const guest = document.getElementById('guest')!;
    let clicks = 0;
    guest.addEventListener('click', () => {
      clicks++;
      dialog.dataset.dismissed = '1';
      dialog.remove();
    });
    const spy = spyClicks();
    try {
      const out = handleWallsPage();
      expect(out.login).toBe('dismissed');
      expect(clicks).toBe(1);
      expect(spy.clicks).toContain(guest);
    } finally {
      spy.restore();
    }
  });

  test('password-only login: needs credentials, no field filled and no control clicked', () => {
    document.body.innerHTML = `
      <div id="login" role="dialog">
        <h2>Sign in</h2>
        <form id="login-form">
          <label for="pass">Password</label>
          <input id="pass" name="password" type="password" autocomplete="current-password" />
          <button type="submit">Sign in</button>
        </form>
      </div>`;
    const pass = document.getElementById('pass') as HTMLInputElement;
    const form = document.getElementById('login-form') as HTMLFormElement;
    let fieldEvents = 0;
    let submits = 0;
    for (const type of ['input', 'change', 'keydown', 'keyup', 'paste']) {
      pass.addEventListener(type, () => fieldEvents++);
    }
    form.addEventListener('submit', (ev) => {
      ev.preventDefault();
      submits++;
    });
    const spy = spyClicks();
    try {
      const out = handleWallsPage();
      expect(out.login).toBe('needs-credentials');
      expect(pass.value).toBe('');
      expect(fieldEvents).toBe(0);
      expect(spy.clicks.length).toBe(0);
      expect(submits).toBe(0);
    } finally {
      spy.restore();
    }
  });
});
