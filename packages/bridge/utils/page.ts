// Functions injected into the page.
//
// These are serialised by `scripting.executeScript` (and by
// `Runtime.evaluate` in the turbo layer), so each one MUST be self-contained:
// no imports, no closures over module scope, no helper calls. Anything shared
// arrives as an argument. They are exported so unit tests can run them
// directly against a DOM.

/** Read the page the way the server expects it. Same fields and same caps as
 * the turbo layer's expression, so the two layers cannot disagree. */
export function readPage(htmlLimit: number, textLimit: number) {
  const html = document.documentElement ? document.documentElement.outerHTML : '';
  // The navigation's HTTP status when the browser will report it (same-origin
  // navigations do; cross-origin ones may not), 0 otherwise.
  const nav = (performance.getEntriesByType('navigation') || [])[0] as
    | PerformanceNavigationTiming
    | undefined;
  const body = document.body as (HTMLElement & { innerText?: string }) | null;
  // innerText is what a reader sees (it respects CSS); textContent is the
  // fallback for a document that does not implement it.
  const text = body ? (typeof body.innerText === 'string' ? body.innerText : body.textContent || '') : '';
  return {
    url: location.href,
    title: document.title,
    text: text.slice(0, textLimit),
    html: html.slice(0, htmlLimit),
    truncated: html.length > htmlLimit,
    status: (nav && (nav as unknown as { responseStatus?: number }).responseStatus) || 0,
  };
}

export function clickBySelector(selector: string) {
  const el = document.querySelector(selector);
  if (!el) throw new Error(`click: no element for ${selector}`);
  el.scrollIntoView({ block: 'center', inline: 'center' });
  const rect = el.getBoundingClientRect();
  const x = rect.left + rect.width / 2;
  const y = rect.top + rect.height / 2;
  const opts = { bubbles: true, cancelable: true, view: window, clientX: x, clientY: y, button: 0 };
  el.dispatchEvent(new PointerEvent('pointerdown', opts));
  el.dispatchEvent(new MouseEvent('mousedown', opts));
  el.dispatchEvent(new PointerEvent('pointerup', opts));
  el.dispatchEvent(new MouseEvent('mouseup', opts));
  el.dispatchEvent(new MouseEvent('click', opts));
}

export function typeIntoSelector(selector: string, text: string) {
  const el = document.querySelector(selector) as HTMLInputElement | HTMLTextAreaElement | null;
  if (!el) throw new Error(`type: no element for ${selector}`);
  el.focus();
  const proto =
    el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
  const setter = Object.getOwnPropertyDescriptor(proto, 'value')?.set;
  if (setter) setter.call(el, text);
  else el.value = text;
  el.dispatchEvent(new Event('input', { bubbles: true }));
  el.dispatchEvent(new Event('change', { bubbles: true }));
}

export function readFieldAttrs(selector: string) {
  const el = document.querySelector(selector) as HTMLInputElement | null;
  if (!el) return { missing: true };
  return {
    tag: el.tagName,
    type: el.getAttribute('type'),
    name: el.getAttribute('name') || el.name,
    id: el.id,
    autocomplete: el.getAttribute('autocomplete'),
  };
}

export function pressKey(key: string) {
  const el = (document.activeElement || document.body) as HTMLElement;
  const opts = { key, code: key, bubbles: true, cancelable: true };
  const down = new KeyboardEvent('keydown', opts);
  const notPrevented = el.dispatchEvent(down);
  el.dispatchEvent(new KeyboardEvent('keyup', opts));
  // Synthetic events do not run browser defaults, so Enter's submit is done by
  // hand — and only when a real Enter would have submitted: a form with a
  // submit control, or exactly one field. Requesting submit unconditionally
  // would submit multi-field forms a human's Enter would not.
  if (key !== 'Enter' || !notPrevented) return;
  const form = (el.closest && el.closest('form')) as HTMLFormElement | null;
  if (!form || typeof form.requestSubmit !== 'function') return;
  const hasSubmit = !!form.querySelector('input[type=submit], button[type=submit], button:not([type])');
  const singleField = form.elements.length === 1;
  if (hasSubmit || singleField) form.requestSubmit();
}

/**
 * settlePage waits until the page stops moving, and reports how long it took.
 *
 * This replaces a fixed sleep with a real signal. Three conditions must hold at
 * once: no DOM mutation for `quiet_ms`, an unchanged scroll height and element
 * count, and no *finite* animation still running.
 *
 * The `iterations === Infinity` exclusion is the whole trick. Every spinner,
 * pulse and skeleton loader is an infinite animation; waiting for "zero running
 * animations" without it never returns on a page that has one, which is most
 * pages.
 */
export function settlePage(opts: {
  quiet_ms?: number;
  max_ms?: number;
  poll_ms?: number;
}): Promise<{ settled: boolean; reason: string; ms: number }> {
  const quietMs = opts.quiet_ms ?? 500;
  const maxMs = opts.max_ms ?? 10000;
  const pollMs = opts.poll_ms ?? 120;
  const started = performance.now();

  return new Promise((resolve) => {
    let lastMutation = performance.now();
    let lastHeight = document.documentElement ? document.documentElement.scrollHeight : 0;
    let lastNodes = document.getElementsByTagName('*').length;

    const finish = (settled: boolean, reason: string) => {
      try {
        observer.disconnect();
      } catch {
        /* detached */
      }
      resolve({ settled, reason, ms: Math.round(performance.now() - started) });
    };

    const observer = new MutationObserver(() => {
      lastMutation = performance.now();
    });
    try {
      observer.observe(document.documentElement || document, {
        subtree: true,
        childList: true,
        attributes: true,
        characterData: true,
      });
    } catch {
      /* document not observable; the other two signals still work */
    }

    const tick = () => {
      const now = performance.now();
      if (now - started >= maxMs) return finish(false, 'timeout');

      const height = document.documentElement ? document.documentElement.scrollHeight : 0;
      const nodes = document.getElementsByTagName('*').length;

      let animating = 0;
      if (typeof document.getAnimations === 'function') {
        try {
          for (const a of document.getAnimations()) {
            if (!a || a.playState !== 'running') continue;
            const timing = a.effect && a.effect.getComputedTiming ? a.effect.getComputedTiming() : null;
            // Infinity is ambient: a spinner that never stops is not motion
            // this page will finish.
            if (timing && timing.iterations === Infinity) continue;
            animating++;
          }
        } catch {
          animating = 0;
        }
      }

      const quiet = now - lastMutation >= quietMs;
      const stable = height === lastHeight && nodes === lastNodes;
      lastHeight = height;
      lastNodes = nodes;

      if (quiet && stable && animating === 0) return finish(true, 'stable');
      setTimeout(tick, pollMs);
    };

    setTimeout(tick, pollMs);
  });
}

/**
 * scrollAndCollect walks a page that grows as you scroll (an infinite feed, a
 * lazily-hydrated list) and reports what each round added.
 *
 * Growth is measured two ways: rendered text length, and the count of
 * `item_selector` matches when the caller supplies one. The selector is the
 * precise signal; text length is the fallback for feeds that recycle nodes.
 *
 * ponytail: this stops after `quiet_rounds` rounds with no growth, so a feed
 * that loads one item every four rounds is under-collected. Raise quiet_rounds
 * if that shows up; it is not worth a smarter heuristic yet.
 */
export async function scrollAndCollect(opts: {
  max_rounds?: number;
  quiet_rounds?: number;
  step_px?: number;
  pause_ms?: number;
  item_selector?: string;
}): Promise<{
  rounds: Array<{ round: number; scroll_y: number; text_len: number; items: number; grew: boolean }>;
  at_bottom: boolean;
  text_len: number;
  items: number;
}> {
  const maxRounds = opts.max_rounds ?? 8;
  const quietRounds = Math.max(1, opts.quiet_rounds ?? 3);
  const pauseMs = opts.pause_ms ?? 350;
  const itemSelector = opts.item_selector || '';

  const textLen = () => {
    const body = document.body as (HTMLElement & { innerText?: string }) | null;
    if (!body) return 0;
    return (typeof body.innerText === 'string' ? body.innerText : body.textContent || '').length;
  };
  const items = () => (itemSelector ? document.querySelectorAll(itemSelector).length : 0);

  const rounds: Array<{
    round: number;
    scroll_y: number;
    text_len: number;
    items: number;
    grew: boolean;
  }> = [];
  let lastText = textLen();
  let lastItems = items();
  let barren = 0;

  for (let i = 0; i < maxRounds; i++) {
    const step = opts.step_px || Math.max(200, Math.floor(window.innerHeight * 0.9));
    window.scrollBy(0, step);
    await new Promise((r) => setTimeout(r, pauseMs));

    const t = textLen();
    const n = items();
    const grew = t > lastText || n > lastItems;
    rounds.push({ round: i + 1, scroll_y: Math.round(window.scrollY), text_len: t, items: n, grew });

    if (grew) {
      barren = 0;
      lastText = t;
      lastItems = n;
    } else if (++barren >= quietRounds) {
      break;
    }
  }

  const doc = document.documentElement;
  const atBottom = !!doc && Math.ceil(window.scrollY + window.innerHeight) >= doc.scrollHeight - 4;
  // Back to the top: the text already carries everything, and the top is the
  // canonical view for a screenshot taken after this.
  window.scrollTo(0, 0);

  return { rounds, at_bottom: atBottom, text_len: lastText, items: lastItems };
}

/**
 * pageTreeDom returns a pruned outline of the rendered page: the block-level
 * skeleton, each node's accessible-ish role, a short selector path, its box and
 * whether it is actually visible.
 *
 * This is "the page tree" for the scripting layer, so it works on Firefox with
 * no debugger. Roles are inferred from the tag and `role=`; the fidelity of
 * `page_tree: "ax"` (turbo, real accessibility tree) is higher.
 */
export function pageTreeDom(opts: {
  max_nodes?: number;
  max_depth?: number;
  min_text_len?: number;
}): unknown {
  const maxNodes = opts.max_nodes ?? 1200;
  const maxDepth = opts.max_depth ?? 12;
  const minTextLen = opts.min_text_len ?? 0;

  const BLOCK = new Set([
    'DIV', 'SECTION', 'ARTICLE', 'MAIN', 'NAV', 'HEADER', 'FOOTER', 'ASIDE', 'FORM',
    'UL', 'OL', 'LI', 'TABLE', 'THEAD', 'TBODY', 'TR', 'TD', 'TH', 'DL', 'DT', 'DD',
    'FIGURE', 'FIGCAPTION', 'BLOCKQUOTE', 'PRE', 'FIELDSET', 'DETAILS', 'SUMMARY',
    'DIALOG', 'H1', 'H2', 'H3', 'H4', 'H5', 'H6', 'P', 'BUTTON', 'A', 'LABEL',
    'INPUT', 'SELECT', 'TEXTAREA', 'IMG', 'VIDEO', 'CANVAS', 'IFRAME', 'SVG',
  ]);

  const roleOf = (el: Element): string => {
    const explicit = el.getAttribute && el.getAttribute('role');
    if (explicit) return explicit;
    const tag = el.tagName;
    if (tag === 'A' && el.hasAttribute('href')) return 'link';
    if (tag === 'BUTTON') return 'button';
    if (/^H[1-6]$/.test(tag)) return 'heading';
    if (tag === 'NAV') return 'navigation';
    if (tag === 'MAIN') return 'main';
    if (tag === 'HEADER') return 'banner';
    if (tag === 'FOOTER') return 'contentinfo';
    if (tag === 'ASIDE') return 'complementary';
    if (tag === 'FORM') return 'form';
    if (tag === 'INPUT') {
      const t = String(el.getAttribute('type') || 'text').toLowerCase();
      if (t === 'search') return 'searchbox';
      if (t === 'submit' || t === 'button') return 'button';
      if (t === 'checkbox') return 'checkbox';
      return 'textbox';
    }
    if (tag === 'IMG') return 'img';
    if (tag === 'UL' || tag === 'OL') return 'list';
    if (tag === 'LI') return 'listitem';
    if (tag === 'TABLE') return 'table';
    if (tag === 'DETAILS') return 'group';
    if (tag === 'DIALOG') return 'dialog';
    return 'generic';
  };

  const pathOf = (el: Element): string => {
    const parts: string[] = [];
    let cur: Element | null = el;
    let hops = 0;
    while (cur && cur.nodeType === 1 && hops < 4) {
      const tag = cur.tagName.toLowerCase();
      if (cur.id) {
        parts.unshift(`${tag}#${cur.id}`);
        break;
      }
      const parent: Element | null = cur.parentElement;
      if (!parent) {
        parts.unshift(tag);
        break;
      }
      const sameTag = Array.from(parent.children).filter((c) => c.tagName === cur!.tagName);
      const idx = sameTag.indexOf(cur) + 1;
      parts.unshift(sameTag.length > 1 ? `${tag}:nth-of-type(${idx})` : tag);
      cur = parent;
      hops++;
    }
    return parts.join('>');
  };

  let count = 0;

  const walk = (el: Element, depth: number): unknown => {
    if (count >= maxNodes || depth > maxDepth) return null;
    const children: unknown[] = [];
    const rawText = (el.textContent || '').replace(/\s+/g, ' ').trim();
    const textLen = rawText.length;

    let rect: DOMRect | null = null;
    let visible = true;
    try {
      rect = el.getBoundingClientRect();
      const cs = getComputedStyle(el);
      visible =
        cs.display !== 'none' &&
        cs.visibility !== 'hidden' &&
        Number(cs.opacity) > 0 &&
        rect.width > 0 &&
        rect.height > 0;
    } catch {
      visible = true;
    }

    const keep = textLen >= minTextLen;
    if (keep) count++;

    for (const child of Array.from(el.children)) {
      if (!BLOCK.has(child.tagName)) {
        // A non-block wrapper is usually layout; descend without emitting a node
        // so the outline stays readable.
        const deep = walk(child, depth);
        if (deep && typeof deep === 'object' && 'children' in deep) {
          for (const g of (deep as { children: unknown[] }).children) children.push(g);
        }
        continue;
      }
      const node = walk(child, depth + 1);
      if (node) children.push(node);
    }

    if (!keep && children.length === 0) return null;

    const node: Record<string, unknown> = {
      tag: el.tagName.toLowerCase(),
      role: roleOf(el),
      path: pathOf(el),
      text_len: textLen,
      visible,
    };
    if (textLen > 0) node.text = rawText.slice(0, 200);
    if (rect && rect.width + rect.height > 0) {
      node.box = [
        Math.round(rect.left),
        Math.round(rect.top),
        Math.round(rect.width),
        Math.round(rect.height),
      ];
    }
    if (children.length) node.children = children;
    return node;
  };

  const root = document.body || document.documentElement;
  if (!root) return null;
  return walk(root, 0);
}

/**
 * pageMotion reports what is moving and what is pinned, which is the question
 * you must answer before parsing a page of carousels and sticky headers.
 *
 * ponytail: `getComputedStyle` on every element is the expensive part, so it is
 * capped. A page with more than a few thousand elements gets a partial pinned
 * list — the animation list is always complete.
 */
export function pageMotion(): unknown {
  const describe = (el: Element | null | undefined): string | null => {
    if (!el) return null;
    const tag = el.tagName.toLowerCase();
    if (el.id) return `${tag}#${el.id}`;
    const cls = String(el.getAttribute('class') || '').trim().split(/\s+/).filter(Boolean).slice(0, 2);
    return cls.length ? `${tag}.${cls.join('.')}` : tag;
  };

  const animations: Array<{
    play_state: string;
    infinite: boolean;
    duration_ms: number | null;
    target: string | null;
  }> = [];
  if (typeof document.getAnimations === 'function') {
    for (const a of document.getAnimations()) {
      const timing = a.effect && a.effect.getComputedTiming ? a.effect.getComputedTiming() : null;
      // `target` lives on the effect at runtime but is not in the DOM lib type.
      const target = ((a.effect as unknown as { target?: Element | null }) || null)?.target ?? null;
      animations.push({
        play_state: a.playState,
        infinite: !!(timing && timing.iterations === Infinity),
        duration_ms: timing && typeof timing.duration === 'number' ? Math.round(timing.duration) : null,
        target: describe(target),
      });
    }
  }

  const pinned: Array<{ path: string; position: string; box: [number, number, number, number] }> = [];
  let scrollContainer: string | null = null;
  let bestScrollable = 0;

  const all = document.getElementsByTagName('*');
  const cap = Math.min(all.length, 3000);
  for (let i = 0; i < cap; i++) {
    const el = all[i];
    if (!el) continue;
    let cs: CSSStyleDeclaration;
    try {
      cs = getComputedStyle(el);
    } catch {
      continue;
    }
    if ((cs.position === 'fixed' || cs.position === 'sticky') && pinned.length < 40) {
      const r = el.getBoundingClientRect();
      pinned.push({
        path: describe(el) || el.tagName.toLowerCase(),
        position: cs.position,
        box: [Math.round(r.left), Math.round(r.top), Math.round(r.width), Math.round(r.height)],
      });
    }
    const overflows =
      (cs.overflowY === 'auto' || cs.overflowY === 'scroll') &&
      el.scrollHeight > el.clientHeight + 32;
    if (overflows && el.scrollHeight > bestScrollable && el !== document.body) {
      bestScrollable = el.scrollHeight;
      scrollContainer = describe(el);
    }
  }

  return { animations, pinned, scroll_container: scrollContainer };
}

// ------------------------------------------------- control lane (M1)
//
// The ref registry lives in the page as a data attribute: a navigation
// replaces the DOM and every ref with it, which is the clearing rule for free.

/** Snapshot the page as a small outline plus refs for the actionable nodes. */
export function snapshotPage(opts: {
  max_nodes?: number;
  max_depth?: number;
}): {
  url: string;
  title: string;
  outline: string;
  refs: Array<{ ref: string; role: string; name: string; tag: string; visible: boolean }>;
  ref_count: number;
  truncated: boolean;
} {
  const maxNodes = opts.max_nodes ?? 2000;
  const maxDepth = opts.max_depth ?? 14;
  const maxOutline = 2_000_000;
  const refs: Array<{ ref: string; role: string; name: string; tag: string; visible: boolean }> = [];
  const lines: string[] = [];
  let nodes = 0;
  let truncated = false;

  // A random generation per snapshot, not a counter: refs must never repeat
  // across documents, or an old ref could silently hit a new element after a
  // navigation. Opaque to the caller either way.
  const gen = Math.random().toString(36).slice(2, 6) || '1';
  for (const old of Array.from(document.querySelectorAll('[data-tomoshi-ref]'))) {
    old.removeAttribute('data-tomoshi-ref');
  }
  let seq = 0;

  const visibleOf = (el: Element): boolean => {
    try {
      const cs = getComputedStyle(el);
      // An empty opacity is what a DOM without layout returns; only a real
      // numeric zero means invisible.
      const opacity = cs.opacity === '' ? 1 : Number(cs.opacity);
      if (cs.display === 'none' || cs.visibility === 'hidden' || opacity === 0) return false;
      const r = el.getBoundingClientRect();
      return r.width > 0 && r.height > 0;
    } catch {
      return true;
    }
  };

  const roleOf = (el: Element): string => {
    const explicit = el.getAttribute('role');
    if (explicit) return explicit;
    const tag = el.tagName;
    if (tag === 'A') return 'link';
    if (tag === 'BUTTON') return 'button';
    if (tag === 'INPUT') {
      const t = String(el.getAttribute('type') || 'text').toLowerCase();
      if (t === 'submit' || t === 'button' || t === 'reset' || t === 'image') return 'button';
      if (t === 'checkbox') return 'checkbox';
      if (t === 'radio') return 'radio';
      if (t === 'search') return 'searchbox';
      if (t === 'range') return 'slider';
      return 'textbox';
    }
    if (tag === 'TEXTAREA') return 'textbox';
    if (tag === 'SELECT') return 'combobox';
    if (/^H[1-6]$/.test(tag)) return 'heading';
    if (tag === 'IMG') return 'img';
    if (tag === 'NAV') return 'navigation';
    if (tag === 'MAIN') return 'main';
    if (tag === 'HEADER') return 'banner';
    if (tag === 'FOOTER') return 'contentinfo';
    if (tag === 'ASIDE') return 'complementary';
    if (tag === 'FORM') return 'form';
    if (tag === 'DIALOG') return 'dialog';
    if (tag === 'TABLE') return 'table';
    if (tag === 'UL' || tag === 'OL') return 'list';
    if (tag === 'LI') return 'listitem';
    if (tag === 'P') return 'paragraph';
    if (tag === 'LABEL') return 'label';
    return 'generic';
  };

  const nameOf = (el: Element): string => {
    const aria = el.getAttribute('aria-label');
    if (aria && aria.trim()) return aria.trim().slice(0, 80);
    const by = el.getAttribute('aria-labelledby');
    if (by) {
      const text = by
        .split(/\s+/)
        .map((id) => document.getElementById(id)?.textContent || '')
        .join(' ')
        .replace(/\s+/g, ' ')
        .trim();
      if (text) return text.slice(0, 80);
    }
    const tag = el.tagName;
    if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') {
      const id = el.id;
      if (id) {
        const lab = document.querySelector(`label[for="${id.replace(/"/g, '\\"')}"]`);
        if (lab) return (lab.textContent || '').replace(/\s+/g, ' ').trim().slice(0, 80);
      }
      const wrap = el.closest('label');
      if (wrap) return (wrap.textContent || '').replace(/\s+/g, ' ').trim().slice(0, 80);
      const ph = el.getAttribute('placeholder');
      if (ph) return ph.slice(0, 80);
      const nm = el.getAttribute('name');
      if (nm) return nm.slice(0, 80);
      const ty = el.getAttribute('type');
      if (ty) return ty;
    }
    if (tag === 'IMG') return (el.getAttribute('alt') || '').slice(0, 80);
    return (el.textContent || '').replace(/\s+/g, ' ').trim().slice(0, 80);
  };

  const INTERACTIVE = new Set(['A', 'BUTTON', 'INPUT', 'SELECT', 'TEXTAREA', 'SUMMARY']);
  const LANDMARK = new Set(['MAIN', 'NAV', 'HEADER', 'FOOTER', 'ASIDE', 'FORM', 'DIALOG', 'TABLE', 'UL', 'OL']);
  const isInteractive = (el: Element): boolean =>
    INTERACTIVE.has(el.tagName) ||
    el.hasAttribute('onclick') ||
    el.hasAttribute('contenteditable') ||
    ['button', 'link', 'checkbox', 'radio', 'tab', 'menuitem', 'option', 'textbox', 'combobox', 'switch'].includes(
      String(el.getAttribute('role') || ''),
    );

  const walk = (el: Element, depth: number) => {
    if (nodes >= maxNodes || depth > maxDepth) {
      truncated = true;
      return;
    }
    const tag = el.tagName;
    if (tag === 'SCRIPT' || tag === 'STYLE' || tag === 'NOSCRIPT' || tag === 'TEMPLATE') return;
    if (tag === 'INPUT' && String(el.getAttribute('type')).toLowerCase() === 'hidden') return;

    const interactive = isInteractive(el);
    const role = roleOf(el);
    const visible = visibleOf(el);
    if (interactive && !visible) {
      // A hidden control is not actionable, and a ref to it would only fail.
      return;
    }
    const direct = Array.from(el.childNodes)
      .filter((n) => n.nodeType === 3)
      .map((n) => n.textContent || '')
      .join(' ')
      .replace(/\s+/g, ' ')
      .trim();

    if (interactive || /^H[1-6]$/.test(tag) || LANDMARK.has(tag)) {
      const name = nameOf(el);
      let line = `- ${role}`;
      if (name) line += ` "${name}"`;
      if (interactive) {
        const ref = `@${gen}${(seq++).toString(36)}`;
        el.setAttribute('data-tomoshi-ref', ref);
        refs.push({ ref, role, name, tag: tag.toLowerCase(), visible });
        line += ` ref=${ref}`;
      }
      lines.push('  '.repeat(Math.min(depth, 10)) + line);
      nodes++;
    } else if (direct.length >= 3) {
      lines.push('  '.repeat(Math.min(depth, 10)) + `- text "${direct.slice(0, 160)}"`);
      nodes++;
    }
    for (const child of Array.from(el.children)) walk(child, depth + 1);
  };

  const root = document.body || document.documentElement;
  if (root) walk(root, 0);
  return {
    url: location.href,
    title: document.title,
    outline: lines.join('\n').slice(0, maxOutline),
    refs,
    ref_count: refs.length,
    truncated,
  };
}

/** Resolve a target and report its clickable centre after scrolling it into
 * view, for trusted CDP input. */
export function targetRect(target: { ref?: string; selector?: string }): {
  ok: boolean;
  x?: number;
  y?: number;
  error?: string;
} {
  const el = target.ref
    ? document.querySelector(`[data-tomoshi-ref="${target.ref.replace(/"/g, '\\"')}"]`)
    : target.selector
      ? document.querySelector(target.selector)
      : null;
  if (!el) {
    return {
      ok: false,
      error: target.ref
        ? `ref ${target.ref} expired, take a new snapshot`
        : `no element for ${target.selector}`,
    };
  }
  el.scrollIntoView({ block: 'center', inline: 'center' });
  const rect = el.getBoundingClientRect();
  if (!rect.width && !rect.height) return { ok: false, error: 'element has no box' };
  return { ok: true, x: rect.left + rect.width / 2, y: rect.top + rect.height / 2 };
}

/** Focus a target for trusted text input and put the caret where the mode
 * needs it: all selected for fill (insertText replaces), at the end for type.
 * kind "select" means CDP text input cannot drive it; use the synthetic path. */
export function focusTarget(
  target: { ref?: string; selector?: string },
  mode: 'fill' | 'type',
): { ok: boolean; kind?: 'editable' | 'select'; error?: string } {
  const el = target.ref
    ? document.querySelector(`[data-tomoshi-ref="${target.ref.replace(/"/g, '\\"')}"]`)
    : target.selector
      ? document.querySelector(target.selector)
      : null;
  if (!el) {
    return {
      ok: false,
      error: target.ref
        ? `ref ${target.ref} expired, take a new snapshot`
        : `no element for ${target.selector}`,
    };
  }
  (el as HTMLElement).focus();
  if (el instanceof HTMLSelectElement) return { ok: true, kind: 'select' };
  if (mode === 'fill') {
    if (el instanceof HTMLInputElement || el instanceof HTMLTextAreaElement) {
      // Number/date inputs reject select(); insertText still lands at the caret.
      try {
        el.select();
      } catch {
        /* selection unsupported on this input type */
      }
    } else if ((el as HTMLElement).isContentEditable) {
      const range = document.createRange();
      range.selectNodeContents(el);
      const sel = window.getSelection();
      sel?.removeAllRanges();
      sel?.addRange(range);
    }
  } else if (el instanceof HTMLInputElement || el instanceof HTMLTextAreaElement) {
    const end = String(el.value ?? '').length;
    try {
      el.setSelectionRange(end, end);
    } catch {
      /* not a text input */
    }
  }
  return { ok: true, kind: 'editable' };
}

/** Field attributes of a ref/selector target, for the credential guard. */
export function targetAttrs(target: { ref?: string; selector?: string }): {
  missing?: boolean;
  tag?: string;
  type?: string | null;
  name?: string | null;
  id?: string | null;
  autocomplete?: string | null;
} {
  const el = target.ref
    ? document.querySelector(`[data-tomoshi-ref="${target.ref.replace(/"/g, '\\"')}"]`)
    : target.selector
      ? document.querySelector(target.selector)
      : null;
  if (!el) return { missing: true };
  const input = el as HTMLInputElement;
  return {
    tag: el.tagName,
    type: el.getAttribute('type'),
    name: el.getAttribute('name') || input.name,
    id: el.id,
    autocomplete: el.getAttribute('autocomplete'),
  };
}

/** Click one ref/selector target with the full pointer event sequence. Returns
 * a refusal instead of throwing: executeScript can swallow a page exception. */
export function clickTarget(target: { ref?: string; selector?: string }): { ok: boolean; error?: string } {
  const el = target.ref
    ? document.querySelector(`[data-tomoshi-ref="${target.ref.replace(/"/g, '\\"')}"]`)
    : target.selector
      ? document.querySelector(target.selector)
      : null;
  if (!el) {
    return {
      ok: false,
      error: target.ref
        ? `ref ${target.ref} expired, take a new snapshot`
        : `click: no element for ${target.selector}`,
    };
  }
  el.scrollIntoView({ block: 'center', inline: 'center' });
  const rect = el.getBoundingClientRect();
  const opts = {
    bubbles: true,
    cancelable: true,
    view: window,
    clientX: rect.left + rect.width / 2,
    clientY: rect.top + rect.height / 2,
    button: 0,
  };
  el.dispatchEvent(new PointerEvent('pointerdown', opts));
  el.dispatchEvent(new MouseEvent('mousedown', opts));
  el.dispatchEvent(new PointerEvent('pointerup', opts));
  el.dispatchEvent(new MouseEvent('mouseup', opts));
  el.dispatchEvent(new MouseEvent('click', opts));
  return { ok: true };
}

/** Set a target's value and fire input/change, the way a paste would. */
export function fillTarget(
  target: { ref?: string; selector?: string },
  text: string,
): { ok: boolean; error?: string } {
  const el = target.ref
    ? document.querySelector(`[data-tomoshi-ref="${target.ref.replace(/"/g, '\\"')}"]`)
    : target.selector
      ? document.querySelector(target.selector)
      : null;
  if (!el) {
    return {
      ok: false,
      error: target.ref
        ? `ref ${target.ref} expired, take a new snapshot`
        : `fill: no element for ${target.selector}`,
    };
  }
  const field = el as HTMLInputElement | HTMLTextAreaElement | HTMLSelectElement;
  field.focus();
  if (el instanceof HTMLSelectElement) {
    field.value = text;
  } else if ((el as HTMLElement).isContentEditable) {
    (el as HTMLElement).textContent = text;
  } else {
    const proto = el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
    const setter = Object.getOwnPropertyDescriptor(proto, 'value')?.set;
    if (setter) setter.call(field, text);
    else field.value = text;
  }
  field.dispatchEvent(new Event('input', { bubbles: true }));
  field.dispatchEvent(new Event('change', { bubbles: true }));
  return { ok: true };
}

/** Type into a target one character at a time, with the events a key press
 * would produce, so frameworks that listen per key see the same sequence. */
export function typeTarget(
  target: { ref?: string; selector?: string },
  text: string,
): { ok: boolean; error?: string } {
  const el = target.ref
    ? document.querySelector(`[data-tomoshi-ref="${target.ref.replace(/"/g, '\\"')}"]`)
    : target.selector
      ? document.querySelector(target.selector)
      : null;
  if (!el) {
    return {
      ok: false,
      error: target.ref
        ? `ref ${target.ref} expired, take a new snapshot`
        : `type: no element for ${target.selector}`,
    };
  }
  const field = el as HTMLInputElement | HTMLTextAreaElement;
  field.focus();
  const proto = el instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
  const setter = Object.getOwnPropertyDescriptor(proto, 'value')?.set;
  let cur = String(field.value ?? '');
  for (const ch of text) {
    el.dispatchEvent(new KeyboardEvent('keydown', { key: ch, bubbles: true, cancelable: true }));
    el.dispatchEvent(new KeyboardEvent('keypress', { key: ch, bubbles: true, cancelable: true }));
    cur += ch;
    if (setter) setter.call(field, cur);
    else field.value = cur;
    el.dispatchEvent(new InputEvent('input', { bubbles: true, data: ch, inputType: 'insertText' }));
    el.dispatchEvent(new KeyboardEvent('keyup', { key: ch, bubbles: true, cancelable: true }));
  }
  el.dispatchEvent(new Event('change', { bubbles: true }));
  return { ok: true };
}

/** Scroll the window by px (one viewport when px is 0). */
export function scrollPage(px: number) {
  window.scrollBy(0, px || window.innerHeight);
  return { x: Math.round(window.scrollX), y: Math.round(window.scrollY) };
}

/** Wait for a selector, a text, a duration, or all of the ones given. */
export async function waitPage(opts: {
  selector?: string;
  text?: string;
  ms?: number;
}): Promise<{ ok: boolean; reason: string }> {
  const deadline = Date.now() + (opts.ms && opts.ms > 0 ? opts.ms : 5000);
  const pending = () => {
    if (opts.selector && !document.querySelector(opts.selector)) return `selector ${opts.selector} did not appear`;
    if (opts.text) {
      const body = document.body as (HTMLElement & { innerText?: string }) | null;
      const hay = body ? (typeof body.innerText === 'string' ? body.innerText : body.textContent || '') : '';
      if (!hay.includes(opts.text)) return `text ${opts.text} did not appear`;
    }
    return '';
  };
  if (!opts.selector && !opts.text) {
    await new Promise((r) => setTimeout(r, Math.min(opts.ms || 0, deadline - Date.now())));
    return { ok: true, reason: 'waited' };
  }
  while (Date.now() < deadline) {
    const why = pending();
    if (!why) return { ok: true, reason: 'met' };
    await new Promise((r) => setTimeout(r, 200));
  }
  return { ok: false, reason: pending() || 'wait timed out' };
}

/** Readable text of the page, or of one selector. Structured for the same
 * reason the actions are: a page exception is not reliably reported. */
export function readText(selector?: string): { ok: boolean; text?: string; error?: string } {
  const el = selector ? document.querySelector(selector) : document.body;
  if (!el) return { ok: false, error: `text: no element for ${selector}` };
  const text = (el as HTMLElement).innerText ?? el.textContent ?? '';
  return { ok: true, text: text.slice(0, 2_000_000) };
}

/** Where the tab is now, for the {url,title} result every action returns. */
export function pageInfo(): { url: string; title: string } {
  return { url: location.href, title: document.title };
}

/**
 * handoffCard draws the "your turn" card in an open shadow root and reports the
 * human's choice to the background. It is an affordance, not a boundary: it
 * types nothing, reads no page values and never continues on its own. The open
 * root is deliberate (the E2E has to reach Continue from the page side); the
 * `isTrusted` guard is what keeps a page-synthesised click from answering.
 */
export function handoffCard(opts: {
  handoffId: string;
  message: string;
  origin: string;
  timeoutMs: number;
}) {
  for (const old of Array.from(document.querySelectorAll('tomoshi-handoff'))) old.remove();

  const notify = (payload: Record<string, unknown>) => {
    try {
      const rt = (globalThis as any).browser?.runtime || (globalThis as any).chrome?.runtime;
      const sent = rt?.sendMessage?.(payload);
      if (sent && typeof sent.catch === 'function') sent.catch(() => {});
    } catch {
      /* the card must never throw into the page */
    }
  };

  const host = document.createElement('tomoshi-handoff');
  host.setAttribute('data-tomoshi-handoff', opts.handoffId);
  // A zero-size anchor: the card is fixed to the viewport, and the host itself
  // must never sit over the page and swallow the human's clicks.
  host.style.cssText =
    'all: initial; position: fixed; right: 16px; bottom: 16px; width: 0; height: 0; z-index: 2147483647;';
  const root = host.attachShadow({ mode: 'open' });

  const style = document.createElement('style');
  style.textContent = `
    .stack { position: fixed; right: 16px; bottom: 16px; display: flex;
      flex-direction: column; align-items: flex-end; gap: 8px;
      font: 13px/1.4 ui-sans-serif, system-ui, -apple-system, "Segoe UI", sans-serif; color: #111827; }
    .pill { display: inline-flex; align-items: center; gap: 8px;
      padding: 6px 10px; border-radius: 999px; background: rgba(17,24,39,.92);
      color: #f9fafb; font-size: 12px; box-shadow: 0 2px 10px rgba(0,0,0,.25); }
    .dot { width: 7px; height: 7px; border-radius: 50%; background: #34d399; }
    .wait { color: #fbbf24; font-weight: 600; }
    .card { width: min(360px, calc(100vw - 32px)); background: #fff;
      color: #111827; border-radius: 12px; border: 1px solid rgba(17,24,39,.12);
      box-shadow: 0 12px 32px rgba(0,0,0,.22); padding: 14px 16px; box-sizing: border-box; }
    .head { display: flex; align-items: baseline; justify-content: space-between; gap: 8px; }
    h2 { margin: 0; font-size: 15px; font-weight: 700; }
    .origin { font: 11px ui-monospace, SFMono-Regular, Menlo, monospace; color: #6b7280;
      overflow-wrap: anywhere; }
    .msg { margin: 8px 0 12px; font-size: 13px; color: #374151; white-space: pre-wrap; }
    .actions { display: flex; gap: 8px; }
    button { font: inherit; font-size: 12px; border-radius: 8px; padding: 7px 12px;
      border: 1px solid transparent; cursor: pointer; }
    .primary { background: #111827; color: #fff; }
    .secondary { background: transparent; color: #374151; border-color: rgba(17,24,39,.2); }
    button:focus-visible { outline: 2px solid #2563eb; outline-offset: 2px; }
    @media (prefers-color-scheme: dark) {
      .card { background: #111827; color: #f9fafb; border-color: rgba(255,255,255,.14); }
      .msg { color: #d1d5db; }
      .origin { color: #9ca3af; }
      .primary { background: #f9fafb; color: #111827; }
      .secondary { color: #e5e7eb; border-color: rgba(255,255,255,.24); }
    }
    @media (prefers-reduced-motion: no-preference) {
      .card { animation: card-in 140ms ease-out; }
      @keyframes card-in { from { transform: translateY(6px); opacity: 0; } to { transform: none; opacity: 1; } }
    }
  `;
  root.appendChild(style);

  const stack = document.createElement('div');
  stack.className = 'stack';

  const pill = document.createElement('div');
  pill.className = 'pill';
  const dot = document.createElement('span');
  dot.className = 'dot';
  const pillText = document.createElement('span');
  pillText.textContent = 'Tomoshi is using this tab';
  const wait = document.createElement('span');
  wait.className = 'wait';
  wait.textContent = 'Waiting for you';
  pill.append(dot, pillText, wait);

  const card = document.createElement('div');
  card.className = 'card';
  card.setAttribute('role', 'dialog');
  card.setAttribute('aria-label', 'Tomoshi needs your help');
  const head = document.createElement('div');
  head.className = 'head';
  const title = document.createElement('h2');
  title.textContent = 'Your turn';
  const origin = document.createElement('span');
  origin.className = 'origin';
  origin.textContent = opts.origin;
  head.append(title, origin);
  const msg = document.createElement('p');
  msg.className = 'msg';
  msg.textContent = opts.message;
  const actions = document.createElement('div');
  actions.className = 'actions';

  const answer = (cancelled: boolean) => (ev: Event) => {
    if (!ev.isTrusted) return; // a page can click this open root; only a person may answer
    notify({
      action: 'handoff.complete',
      handoff_id: opts.handoffId,
      ...(cancelled ? { cancelled: true } : {}),
    });
    host.remove();
  };
  const cont = document.createElement('button');
  cont.type = 'button';
  cont.className = 'primary';
  cont.textContent = 'Continue';
  cont.addEventListener('click', answer(false));
  const takeBack = document.createElement('button');
  takeBack.type = 'button';
  takeBack.className = 'secondary';
  takeBack.textContent = 'Take back tab';
  takeBack.addEventListener('click', answer(true));
  actions.append(cont, takeBack);
  card.append(head, msg, actions);
  stack.append(pill, card);
  root.appendChild(stack);
  (document.documentElement || document.body).appendChild(host);

  if (opts.timeoutMs > 0) {
    setTimeout(() => {
      if (!host.isConnected) return;
      host.remove();
      notify({ action: 'handoff.timeout', handoff_id: opts.handoffId });
    }, opts.timeoutMs + 500);
  }
}

/** Withdraw the handoff card, or every one when the id is empty. */
export function removeHandoffCard(handoffId: string) {
  for (const el of Array.from(document.querySelectorAll('tomoshi-handoff'))) {
    if (!handoffId || el.getAttribute('data-tomoshi-handoff') === handoffId) el.remove();
  }
  return true;
}

/**
 * handleWallsPage dismisses non-credential walls and returns codes only — never
 * page text, and never a typed value. Anything that needs data (a birth date, a
 * password) is reported for handoff instead.
 */
export function handleWallsPage(): { cookie?: string; terms?: boolean; age?: string; login?: string } {
  try {
    const out: { cookie?: string; terms?: boolean; age?: string; login?: string } = {};

    const norm = (s: string | null | undefined) =>
      String(s || '').replace(/\s+/g, ' ').trim().toLowerCase();

    const visible = (el: Element): boolean => {
      let cur: Element | null = el;
      while (cur && cur.nodeType === 1) {
        let cs: CSSStyleDeclaration;
        try {
          cs = getComputedStyle(cur);
        } catch {
          return true;
        }
        if (
          cs.display === 'none' ||
          cs.visibility === 'hidden' ||
          cs.visibility === 'collapse' ||
          (cs.opacity !== '' && Number(cs.opacity) === 0)
        ) {
          return false;
        }
        cur = cur.parentElement;
      }
      const he = el as HTMLElement;
      // A layout-less DOM leaves offsetParent undefined; style checks are all it has.
      if (he.offsetParent === undefined) return true;
      try {
        if (he.offsetParent !== null) return true;
        return typeof he.getClientRects === 'function' && he.getClientRects().length > 0;
      } catch {
        return true;
      }
    };

    const click = (el: Element): boolean => {
      try {
        (el as HTMLElement).scrollIntoView?.({ block: 'center' });
      } catch {
        /* no layout engine or detached node */
      }
      try {
        (el as HTMLElement).click();
        return true;
      } catch {
        return false;
      }
    };

    const controls = (): Element[] =>
      Array.from(document.querySelectorAll('button, a, [role="button"]')).filter(visible);

    const textOf = (el: Element) => norm(el.textContent || el.getAttribute('aria-label'));

    const firstByText = (list: Element[], words: readonly string[]): Element | null => {
      for (const word of words) {
        const hit = list.find((el) => textOf(el) === word);
        if (hit) return hit;
      }
      return null;
    };

    // Known CMP ids first; a reject-only banner still gets an explicit code.
    const cmpAccept = [
      '#onetrust-accept-btn-handler',
      '#CybotCookiebotDialogBodyLevelButtonLevelOptinAllowAll',
    ];
    const cmpReject = [
      '#onetrust-reject-all-handler',
      '#CybotCookiebotDialogBodyLevelButtonLevelOptinDeclineAll',
      '#CybotCookiebotDialogBodyButtonDecline',
    ];
    let cookieEl: Element | null = null;
    let cookieCode = 'accepted';
    for (const sel of cmpAccept) {
      const el = document.querySelector(sel);
      if (el && visible(el)) {
        cookieEl = el;
        break;
      }
    }
    if (!cookieEl) {
      for (const sel of cmpReject) {
        const el = document.querySelector(sel);
        if (el && visible(el)) {
          cookieEl = el;
          cookieCode = 'rejected';
          break;
        }
      }
    }
    if (!cookieEl) {
      const acceptWords = [
        'accept all', 'allow all', 'accept', 'agree', 'i agree', 'ok', 'got it', 'allow cookies',
      ];
      cookieEl = firstByText(controls(), acceptWords);
    }
    if (cookieEl && click(cookieEl)) out.cookie = cookieCode;

    // Age gate: affirm only when no date-of-birth field needs real data.
    const body = document.body as (HTMLElement & { innerText?: string }) | null;
    const bodyText = body
      ? (typeof body.innerText === 'string' ? body.innerText : body.textContent || '')
      : '';
    if (
      /i am (18|over 18|of legal age)|are you (18|over)|age (verification|gate)|confirm your age/i.test(
        bodyText,
      )
    ) {
      const dobInput = Array.from(document.querySelectorAll('input')).some((el) => {
        const type = String(el.getAttribute('type') || '').toLowerCase();
        const attrs = `${el.getAttribute('name') || ''} ${el.id || ''} ${el.getAttribute('placeholder') || ''}`;
        return (
          (type === 'date' || /dob|birth|age|mm\s*\/|dd\s*\//i.test(attrs)) && visible(el)
        );
      });
      if (dobInput) {
        out.age = 'needs-data';
      } else {
        const affirmWords = [
          'i am 18+', "i'm 18", 'i am over 18', 'enter', 'continue', 'yes', 'i confirm',
        ];
        const ctrls = controls();
        const hit =
          firstByText(ctrls, affirmWords) ||
          ctrls.find((el) => /^(i am 18|i'?m 18|i am over 18|i am of legal age)/i.test(textOf(el))) ||
          null;
        if (hit && click(hit)) out.age = 'affirmed';
      }
    }

    const isGate = (el: Element): boolean => {
      if (el.getAttribute('role') === 'dialog' || el.tagName === 'DIALOG') return true;
      let cs: CSSStyleDeclaration;
      try {
        cs = getComputedStyle(el);
      } catch {
        return false;
      }
      if (cs.position !== 'fixed' && cs.position !== 'absolute') return false;
      let r: DOMRect | null = null;
      try {
        r = el.getBoundingClientRect();
      } catch {
        r = null;
      }
      const vw = window.innerWidth || 0;
      const vh = window.innerHeight || 0;
      if (r && vw > 0 && vh > 0 && r.left <= 1 && r.top <= 1 && r.right >= vw - 1 && r.bottom >= vh - 1) {
        return true;
      }
      if (r && vw > 0 && r.width >= vw * 0.8 && r.height > 0) return true;
      // getComputedStyle does not resolve shorthands in every DOM; check inline too.
      const st = (el as HTMLElement).style;
      if (st) {
        const inset0 =
          ((st.top === '0px' || st.top === '0') &&
            (st.left === '0px' || st.left === '0') &&
            (st.right === '0px' || st.right === '0') &&
            (st.bottom === '0px' || st.bottom === '0')) ||
          norm(st.inset) === '0';
        if (inset0) return true;
        const w = st.width || '';
        const pct = parseFloat(w);
        if (w.endsWith('%') && pct >= 80) return true;
        if (vw > 0 && pct >= vw * 0.8) return true;
      }
      const cw = parseFloat(cs.width || '0');
      return vw > 0 && cw >= vw * 0.8;
    };

    const all = Array.from(document.querySelectorAll('*')).slice(0, 3000);
    const gates = all.filter((el) => visible(el) && isGate(el));

    // Terms: only an agree control inside a dialog or viewport-covering overlay.
    const agreeWords = [
      'accept terms', 'agree to the terms', 'i agree', 'accept & continue', 'accept and continue',
    ];
    for (const gate of gates) {
      const agree = firstByText(
        Array.from(gate.querySelectorAll('button, a, [role="button"]')).filter(visible),
        agreeWords,
      );
      if (agree && click(agree)) {
        out.terms = true;
        break;
      }
    }

    // Login wall: dismiss if a close/guest control exists, otherwise hand off.
    const closeEl = gates
      .filter((g) => g.getAttribute('role') === 'dialog' || g.tagName === 'DIALOG')
      .flatMap((g) => Array.from(g.querySelectorAll('button')).filter(visible))
      .find((b) => /close|cancel/i.test(b.getAttribute('aria-label') || ''));
    const guestWords = [
      'continue as guest', 'browse as guest', 'skip for now', 'maybe later',
      'not now', 'no thanks', 'continue without an account',
    ];
    const dismiss = closeEl || firstByText(controls(), guestWords);
    if (dismiss && click(dismiss)) {
      out.login = 'dismissed';
    } else if (!dismiss) {
      const pwd = Array.from(document.querySelectorAll('input')).some(
        (el) => String(el.getAttribute('type') || '').toLowerCase() === 'password' && visible(el),
      );
      const emailAndField = gates.some((g) => {
        const email = g.querySelector(
          'input[type="email"], input[name*="email"], input[id*="email"], input[placeholder*="email"]',
        );
        return !!email && g.querySelectorAll('input').length >= 2 && visible(g);
      });
      if (pwd || emailAndField) out.login = 'needs-credentials';
    }
    return out;
  } catch {
    // Injected into arbitrary pages; a page exception must never propagate.
    return {};
  }
}
