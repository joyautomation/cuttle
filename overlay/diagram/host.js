// The seam between the review card and Nautilus's diagram viewer. It runs
// before the viewer's bundle and does three things:
//  - it stands in for VS Code's acquireVsCodeApi, so the viewer's only way
//    out is this: the 'ready' handshake goes to the card, every edit or
//    selection message is dropped (the viewer is read-only here);
//  - it drops every message that did not come from the card that framed
//    this page (event.source), before the viewer's own listener sees it. A
//    capture listener on the window runs first;
//  - it keeps the viewer's saved view state in memory only.
// The page is framed with sandbox="allow-scripts" (no allow-same-origin) and
// its CSP forbids every network request, so what it draws is what the card
// sends it as parsed JSON.
(function () {
	'use strict';
	var card = window.parent;
	window.addEventListener('message', function (ev) {
		if (ev.source !== card || card === window) ev.stopImmediatePropagation();
	}, true);
	// The card asks for a readable zoom ({type:'cuttleZoom', target}, from the card only: the
	// listener above has already dropped the rest). The viewer fits the picture once, and on a
	// phone that is a small zoom; this presses the viewer's own zoom-in button until the readout
	// reaches the target, so the viewer's pan, + / - and fit all keep working afterwards.
	window.addEventListener('message', function (ev) {
		var d = ev.data;
		if (ev.source !== card || card === window || !d || d.type !== 'cuttleZoom' || typeof d.target !== 'number') return;
		var last = '', same = 0, tries = 0;
		var t = setInterval(function () {
			var pct = document.querySelector('.zpct');
			var now = pct ? pct.textContent : '';
			same = now && now === last ? same + 1 : 0;
			last = now;
			if (++tries > 60) return clearInterval(t);
			if (same < 3) return; // the viewer's one-time fit is still settling
			clearInterval(t);
			var plus = document.querySelector('button[aria-label="zoom in"]');
			for (var i = 0; i < 8 && plus && !plus.disabled; i++) {
				var z = parseInt((document.querySelector('.zpct') || {}).textContent, 10) / 100;
				if (z >= d.target) break;
				plus.click();
			}
		}, 100);
	});
	// The FBD view opens either at a readable zoom on the top-left (a big program) or, when everything
	// fits, on a fit that it can work out before every block has its size, which cuts the bottom off.
	// Once the picture has settled:
	//  - a big program is marked (host.html then shows the overview map in a wide view);
	//  - a fitted one gets the viewer's own fit button pressed, unless the person has touched the
	//    viewer by then: the picture never moves under somebody's hand.
	// The press goes away once the viewer frames only after every node is measured.
	// The clock is requestAnimationFrame: off screen it sleeps exactly when the viewer does, and a
	// picture the viewer hasn't framed yet (no transform, or the starting one) is never judged.
	var watching = false, touched = false;
	['pointerdown', 'wheel', 'keydown'].forEach(function (type) {
		window.addEventListener(type, function () { touched = true; }, { capture: true, passive: true });
	});
	window.addEventListener('message', function (ev) {
		if (ev.source !== card || card === window || watching) return;
		watching = true;
		var opened = 0, last = '', still = 0, framed = 0, unframed = 0, before = 0;
		requestAnimationFrame(function tick(ts) {
			var step = before ? Math.min(ts - before, 50) : 0; // a sleep counts as one short frame
			before = ts;
			var view = document.querySelector('.svelte-flow__viewport');
			var now = view && document.querySelector('.svelte-flow__node') ? view.style.transform : '';
			var zoom = /scale\(([\d.]+)\)/.exec(now);
			if (!zoom || now === 'translate(0px, 0px) scale(1)') {
				// A ladder, an SFC or an empty diagram is never framed: that wait ends too, counted
				// in awake time like the other.
				unframed += step;
				if (unframed < 6000) requestAnimationFrame(tick);
				return;
			}
			if (!opened) opened = parseFloat(zoom[1]); // the viewer's own choice
			still = now === last ? still + step : 0;
			last = now;
			framed += step;
			if (still < 300) { if (framed < 6000) requestAnimationFrame(tick); return; }
			if (opened <= 0.901) { // 0.9: the viewer's readable floor
				var pane = document.querySelector('.svelte-flow').getBoundingClientRect();
				var outside = [].some.call(document.querySelectorAll('.svelte-flow__node'), function (n) {
					var r = n.getBoundingClientRect();
					return r.right > pane.right || r.bottom > pane.bottom || r.left < pane.left || r.top < pane.top;
				});
				if (outside) document.documentElement.classList.add('cuttle-big');
				return;
			}
			var fit = document.querySelector('.svelte-flow__controls-fitview');
			if (!touched && fit) fit.click();
		});
	});
	// Show logic asks for the live, read-only look ({type:'cuttleReadOnly'}, from the card only):
	// the viewer's own marks that belong to editing or to a diff (the "added/removed/changed"
	// legend that SFC shows in its diff mode, the "read-only · Logix export" pill) are hidden by
	// a class that host.html styles. The card's diff keeps them.
	window.addEventListener('message', function (ev) {
		var d = ev.data;
		if (ev.source !== card || card === window || !d || d.type !== 'cuttleReadOnly') return;
		document.documentElement.classList.add('cuttle-ro');
	});
	// In that look the viewer's right-click menu (find references, and in FBD the live writes) is not
	// offered either: the event is stopped before the viewer sees it.
	window.addEventListener('contextmenu', function (ev) {
		if (document.documentElement.classList.contains('cuttle-ro')) { ev.preventDefault(); ev.stopImmediatePropagation(); }
	}, true);
	// A viewer that throws (a model it cannot draw) must not leave an empty canvas under a caption:
	// one fixed message to the card, which shows the text with a plain line.
	var told = false;
	function dead() { if (!told && card !== window) { told = true; card.postMessage({ type: 'error' }, '*'); } }
	window.addEventListener('error', dead);
	window.addEventListener('unhandledrejection', dead);
	// Escape pressed while the focus is inside this page: tell the card (one fixed message), which
	// closes its full-screen view. The card takes it only from this frame's own window.
	document.addEventListener('keydown', function (ev) {
		if (ev.key === 'Escape' && card !== window) card.postMessage({ type: 'escape' }, '*');
	}, true);
	window.acquireVsCodeApi = function () {
		var state = null;
		return {
			postMessage: function (m) {
				// The target origin is '*': this page's origin is opaque and the card
				// checks event.source, not the origin.
				if (m && m.type === 'ready' && card !== window) card.postMessage({ type: 'ready' }, '*');
			},
			getState: function () { return state; },
			setState: function (s) { state = s; },
		};
	};
})();
