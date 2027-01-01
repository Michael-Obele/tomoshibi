package scraper

import "fmt"

// consentScript returns a single JS expression that clicks a cookie banner's
// accept or reject control and evaluates to "accepted", "rejected", or "none".
// Known CMP selectors take priority over generic button text matching; mode
// "reject" tries the reject set first, everything else tries accept first.
func consentScript(mode string) string {
	if mode == "off" || mode == "none" {
		return `"none"`
	}
	order := `["accepted", acceptSelectors, acceptLabels], ["rejected", rejectSelectors, rejectLabels]`
	if mode == "reject" {
		order = `["rejected", rejectSelectors, rejectLabels], ["accepted", acceptSelectors, acceptLabels]`
	}
	return fmt.Sprintf(`(() => {
  const acceptSelectors = [
    '#onetrust-accept-btn-handler',
    '#CybotCookiebotDialogBodyLevelButtonLevelOptinAllowAll',
    '#wt-cli-accept-all-btn',
    '#didomi-notice-agree-button',
    '#cookie-law-info-bar .cli-action--accept',
    '#truste-consent-button',
    '#qc-cmp2-container .qc-cmp2-summary-buttons button:first-child',
    '.cc-btn.cc-allow',
    '#cmpboxbtnyes',
    '#cookie-accept'
  ];
  const rejectSelectors = [
    '#onetrust-reject-all-handler',
    '#CybotCookiebotDialogBodyLevelButtonLevelOptinDeclineAll',
    '#wt-cli-reject-btn',
    '#didomi-notice-disagree-button',
    '#cookie-law-info-bar .cli-action--reject',
    '.cc-btn.cc-deny',
    '#cmpboxbtnno',
    '#cookie-reject'
  ];
  const acceptLabels = new Set([
    'accept all', 'allow all', 'accept', 'agree', 'i agree', 'ok', 'got it', 'allow cookies',
    'accept all cookies', 'allow all cookies', 'accept cookies', 'i accept', 'yes i agree'
  ]);
  const rejectLabels = new Set([
    'reject all', 'decline', 'reject', 'only necessary', 'no thanks', 'necessary only',
    'reject all cookies', 'decline all', 'decline cookies', 'only essential', 'essential only'
  ]);
  const groups = [%s];
  const visible = (el) => {
    if (!el) return false;
    const st = window.getComputedStyle(el);
    if (st && (st.display === 'none' || st.visibility === 'hidden' || st.opacity === '0')) return false;
    return !!(el.offsetWidth || el.offsetHeight || el.getClientRects().length);
  };
  const click = (el) => {
    try { if (el.scrollIntoView) el.scrollIntoView({ block: 'center', inline: 'nearest' }); } catch (e) {}
    try { el.click(); return true; } catch (e) { return false; }
  };
  for (const [result, sels] of groups) {
    for (const sel of sels) {
      let els;
      try { els = document.querySelectorAll(sel); } catch (e) { continue; }
      for (const el of els) {
        if (visible(el) && click(el)) return result;
      }
    }
  }
  const norm = (s) => (s || '').toLowerCase().replace(/[^a-z0-9\s]/g, ' ').replace(/\s+/g, ' ').trim();
  for (const [result, , labels] of groups) {
    const els = document.querySelectorAll('button, a, [role=button]');
    for (const el of els) {
      if (!visible(el)) continue;
      const text = norm(el.innerText || el.textContent || '');
      if (labels.has(text) && click(el)) return result;
    }
  }
  return 'none';
})()`, order)
}
