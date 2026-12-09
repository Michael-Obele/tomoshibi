import { beforeEach, describe, expect, test } from 'bun:test';
import {
  clickTarget,
  fillTarget,
  focusTarget,
  handoffCard,
  pageMotion,
  pageTreeDom,
  readPage,
  readText,
  removeHandoffCard,
  scrollAndCollect,
  settlePage,
  snapshotPage,
  targetAttrs,
  targetRect,
} from '../../utils/page';

// A stub animation in the exact shape the settle predicate inspects.
function animation(iterations: number, playState = 'running') {
  return {
    playState,
    effect: {
      getComputedTiming: () => ({ iterations, duration: 1000 }),
      target: document.body,
    },
  } as unknown as Animation;
}

function stubAnimations(list: Animation[]) {
  (document as unknown as { getAnimations: () => Animation[] }).getAnimations = () => list;
}

beforeEach(() => {
  document.body.innerHTML = '<h1>Hello</h1><p>Some text on the page.</p>';
  delete (document as unknown as { getAnimations?: unknown }).getAnimations;
});

describe('settlePage', () => {
  test('a quiet page settles', async () => {
    const r = await settlePage({ quiet_ms: 30, max_ms: 500, poll_ms: 10 });
    expect(r.settled).toBe(true);
    expect(r.reason).toBe('stable');
    expect(r.ms).toBeLessThan(500);
  });

  // The single most important line in the whole extraction upgrade: every page
  // has a spinner, a pulse or a skeleton, and all of them are infinite. A settle
  // that waits for "no running animations" without excluding those never returns
  // on a real page — so this asserts the exclusion, not just the happy path.
  test('an infinite ambient animation does not block settling', async () => {
    stubAnimations([animation(Infinity)]);
    const r = await settlePage({ quiet_ms: 30, max_ms: 500, poll_ms: 10 });
    expect(r.settled).toBe(true);
  });

  // The same exclusion must not become a blanket ignore: a finite animation is
  // real motion, and reading through it is how a carousel ends up half-rendered.
  test('a finite animation keeps the page unsettled', async () => {
    stubAnimations([animation(1)]);
    const r = await settlePage({ quiet_ms: 20, max_ms: 150, poll_ms: 10 });
    expect(r.settled).toBe(false);
    expect(r.reason).toBe('timeout');
  });

  test('a page that keeps mutating times out rather than lying', async () => {
    const timer = setInterval(() => {
      document.body.appendChild(document.createElement('span'));
    }, 10);
    try {
      const r = await settlePage({ quiet_ms: 60, max_ms: 140, poll_ms: 10 });
      expect(r.settled).toBe(false);
      expect(r.reason).toBe('timeout');
    } finally {
      clearInterval(timer);
    }
  });
});

describe('scrollAndCollect', () => {
  test('reports each round and stops when the page stops growing', async () => {
    let scrolls = 0;
    const original = window.scrollBy;
    (window as unknown as { scrollBy: (x: number, y: number) => void }).scrollBy = () => {
      scrolls += 1;
      // Three rounds of lazy content, then nothing: exactly the shape of an
      // infinite feed that has reached its end.
      if (scrolls <= 3) {
        const p = document.createElement('p');
        p.textContent = 'another item '.repeat(10);
        document.body.appendChild(p);
      }
    };
    try {
      const out = await scrollAndCollect({ max_rounds: 10, quiet_rounds: 2, pause_ms: 5 });
      const grew = out.rounds.filter((r) => r.grew).length;
      expect(out.rounds.length).toBeGreaterThanOrEqual(4);
      expect(out.rounds.length).toBeLessThanOrEqual(6);
      expect(grew).toBeGreaterThan(0);
      expect(out.text_len).toBeGreaterThan(0);
    } finally {
      (window as unknown as { scrollBy: typeof original }).scrollBy = original;
    }
  });

  test('counts items by selector when one is given', async () => {
    const list = document.createElement('div');
    list.innerHTML = '<div class="card">a</div><div class="card">b</div>';
    document.body.appendChild(list);
    const out = await scrollAndCollect({
      max_rounds: 2,
      quiet_rounds: 1,
      pause_ms: 5,
      item_selector: '.card',
    });
    expect(out.items).toBe(2);
  });
});

describe('pageTreeDom', () => {
  test('returns roles, paths and text for the readable structure', () => {
    document.body.innerHTML = `
      <nav><a href="/x">Home</a></nav>
      <main><h1>Title</h1><p>Body copy here.</p></main>`;

    const tree = pageTreeDom({ max_nodes: 100, max_depth: 8 }) as any;
    expect(tree).toBeTruthy();

    const seen: any[] = [];
    const walk = (n: any) => {
      if (!n) return;
      seen.push(n);
      (n.children || []).forEach(walk);
    };
    walk(tree);

    const roles = seen.map((n) => n.role);
    expect(roles).toContain('navigation');
    expect(roles).toContain('main');
    expect(roles).toContain('heading');
    expect(roles).toContain('link');
    expect(seen.find((n) => n.role === 'heading')?.text).toContain('Title');
    expect(seen.every((n) => typeof n.visible === 'boolean')).toBe(true);
    expect(seen.every((n) => typeof n.path === 'string' && n.path.length > 0)).toBe(true);
  });

  test('respects max_nodes', () => {
    document.body.innerHTML = Array.from({ length: 50 }, (_, i) => `<p>para ${i}</p>`).join('');
    const tree = pageTreeDom({ max_nodes: 5, max_depth: 8 }) as any;
    let count = 0;
    const walk = (n: any) => {
      if (!n) return;
      count++;
      (n.children || []).forEach(walk);
    };
    walk(tree);
    expect(count).toBeLessThanOrEqual(5);
  });
});

describe('pageMotion', () => {
  test('reports pinned elements and flags infinite animations', () => {
    document.body.innerHTML = '<div style="position: fixed; top: 0; width: 100px; height: 20px">bar</div>';
    stubAnimations([animation(Infinity), animation(1)]);

    const m = pageMotion() as any;
    expect(m.pinned.length).toBeGreaterThan(0);
    expect(m.pinned[0].position).toBe('fixed');
    expect(m.animations.length).toBe(2);
    expect(m.animations.filter((a: any) => a.infinite).length).toBe(1);
    expect(m.animations.find((a: any) => !a.infinite)?.duration_ms).toBe(1000);
  });
});

describe('readPage', () => {
  test('returns the text and the caps it was given', () => {
    const page = readPage(50, 10);
    expect(page.text.length).toBeLessThanOrEqual(10);
    expect(page.html.length).toBeLessThanOrEqual(50);
    expect(page.truncated).toBe(true);
  });
});

// happy-dom has no layout, so every element measures 0x0. A snapshot treats a
// zero-size control as invisible and would skip all of them; the stub gives the
// fixture a real box so the test exercises the ref logic, not the layout gap.
function stubRects(): () => void {
  const original = Element.prototype.getBoundingClientRect;
  Element.prototype.getBoundingClientRect = function () {
    return {
      x: 0, y: 0, top: 0, left: 0, right: 100, bottom: 20, width: 100, height: 20,
      toJSON: () => ({}),
    } as DOMRect;
  };
  return () => {
    Element.prototype.getBoundingClientRect = original;
  };
}

describe('control page actions', () => {
  test('snapshot assigns refs and a new snapshot invalidates the old ones', () => {
    const restore = stubRects();
    try {
      document.body.innerHTML = `
        <h1>Title</h1>
        <input id="q" placeholder="query" />
        <button>Go</button>
        <a href="/next">Next</a>`;
      const first = snapshotPage({});
      expect(first.refs.length).toBe(3);
      expect(first.outline).toContain('heading "Title"');
      expect(first.outline).toContain('button "Go" ref=');
      expect(first.ref_count).toBe(3);

      const buttonRef = first.refs.find((r) => r.tag === 'button')!.ref;
      expect(document.querySelector(`[data-tomoshi-ref="${buttonRef}"]`)?.textContent).toBe('Go');

      const second = snapshotPage({});
      // Old refs are wiped before the new generation is handed out, so a stale
      // ref can never silently resolve to a different element.
      expect(document.querySelector(`[data-tomoshi-ref="${buttonRef}"]`)).toBeNull();
      expect(second.refs.every((r) => r.ref !== buttonRef)).toBe(true);
    } finally {
      restore();
    }
  });

  test('a stale ref is a clear error, never a silent click', () => {
    const restore = stubRects();
    try {
      document.body.innerHTML = '<button>Go</button>';
      const snap = snapshotPage({});
      const ref = snap.refs[0]!.ref;
      document.body.innerHTML = '<button>Different</button>';
      const out = clickTarget({ ref });
      expect(out.ok).toBe(false);
      expect(out.error).toContain('expired, take a new snapshot');
    } finally {
      restore();
    }
  });

  test('navigation removes refs because the DOM that carried them is gone', () => {
    const restore = stubRects();
    try {
      document.body.innerHTML = '<button>Go</button>';
      const ref = snapshotPage({}).refs[0]!.ref;
      // A navigation replaces the document body; the attribute goes with it.
      document.body.innerHTML = '<h1>Next page</h1>';
      expect(document.querySelector(`[data-tomoshi-ref="${ref}"]`)).toBeNull();
    } finally {
      restore();
    }
  });

  test('fill sets the value and fires input/change', () => {
    const restore = stubRects();
    try {
      document.body.innerHTML = '<input id="q" />';
      let inputs = 0;
      let changes = 0;
      const input = document.getElementById('q') as HTMLInputElement;
      input.addEventListener('input', () => inputs++);
      input.addEventListener('change', () => changes++);
      const ref = snapshotPage({}).refs[0]!.ref;
      const out = fillTarget({ ref }, 'hello');
      expect(out.ok).toBe(true);
      expect(input.value).toBe('hello');
      expect(inputs).toBe(1);
      expect(changes).toBe(1);
    } finally {
      restore();
    }
  });

  test('targetAttrs exposes the fields isCredentialField needs', () => {
    const restore = stubRects();
    try {
      document.body.innerHTML = '<input id="pass" type="password" autocomplete="current-password" />';
      const ref = snapshotPage({}).refs[0]!.ref;
      const attrs = targetAttrs({ ref });
      expect(attrs.type).toBe('password');
      expect(attrs.autocomplete).toBe('current-password');
      expect(attrs.missing).toBeUndefined();
    } finally {
      restore();
    }
  });

  test('text reads the page or one element', () => {
    document.body.innerHTML = '<p id="a">first</p><p>second</p>';
    expect(readText().text).toContain('second');
    expect(readText('#a').text).toBe('first');
    expect(readText('#missing').ok).toBe(false);
  });

  test('targetRect centres a ref and refuses a stale one', () => {
    const restore = stubRects();
    try {
      document.body.innerHTML = '<button>Go</button>';
      const ref = snapshotPage({}).refs[0]!.ref;
      const box = targetRect({ ref });
      expect(box.ok).toBe(true);
      expect(box.x).toBe(50);
      expect(box.y).toBe(10);
      expect(targetRect({ ref: '@missing' }).ok).toBe(false);
    } finally {
      restore();
    }
  });

  test('focusTarget selects all for fill and parks the caret at the end for type', () => {
    document.body.innerHTML = '<input id="q" value="hello" />';
    const input = document.getElementById('q') as HTMLInputElement;
    expect(focusTarget({ selector: '#q' }, 'fill').kind).toBe('editable');
    expect(input.selectionStart).toBe(0);
    expect(input.selectionEnd).toBe(5);
    expect(focusTarget({ selector: '#q' }, 'type').kind).toBe('editable');
    expect(input.selectionStart).toBe(5);
    expect(focusTarget({ selector: '#missing' }, 'fill').ok).toBe(false);
  });
});

describe('handoff card', () => {
  test('renders in an open shadow root and withdraws on request', () => {
    handoffCard({ handoffId: 'hof_1', message: 'Please sign in', origin: 'https://example.com', timeoutMs: 0 });
    const host = document.querySelector('tomoshi-handoff') as HTMLElement & { shadowRoot: ShadowRoot | null };
    expect(host).toBeTruthy();
    expect(host.shadowRoot).toBeTruthy();
    const text = host.shadowRoot!.textContent || '';
    expect(text).toContain('Your turn');
    expect(text).toContain('Please sign in');
    expect(text).toContain('https://example.com');
    expect(text).toContain('Continue');
    expect(text).toContain('Take back tab');

    // A page-synthesised click is not the human: the card must stay.
    const cont = [...host.shadowRoot!.querySelectorAll('button')].find((b) => b.textContent === 'Continue')!;
    cont.click();
    expect(document.querySelector('tomoshi-handoff')).toBeTruthy();

    removeHandoffCard('hof_1');
    expect(document.querySelector('tomoshi-handoff')).toBeNull();
  });

  test('a second handoff replaces the first card', () => {
    handoffCard({ handoffId: 'hof_a', message: 'first', origin: 'https://a.test', timeoutMs: 0 });
    handoffCard({ handoffId: 'hof_b', message: 'second', origin: 'https://b.test', timeoutMs: 0 });
    const hosts = document.querySelectorAll('tomoshi-handoff');
    expect(hosts.length).toBe(1);
    expect(hosts[0]!.getAttribute('data-tomoshi-handoff')).toBe('hof_b');
  });
});
