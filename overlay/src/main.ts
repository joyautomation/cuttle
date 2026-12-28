import { mount } from 'svelte';
import App from './App.svelte';
import FrontApp from './FrontApp.svelte';
import Login from './Login.svelte';
import { FRONT } from './api';

// The cuttle front's own pages (/_cuttle/...) get the full app with the review card. Every
// other page, on any listener, gets only the overlay. The server enforces this too.
if (location.origin === FRONT && location.pathname.startsWith('/_cuttle/')) {
	document.body.replaceChildren();
	// The browser's own margin and white page would frame these dark pages with a white edge.
	document.body.style.margin = '0';
	document.documentElement.style.background = '#161614';
	mount(location.pathname === '/_cuttle/login' ? Login : FrontApp, { target: document.body });
} else {
	// One shadow root keeps the overlay's CSS and the plant page's CSS apart.
	const host = document.createElement('div');
	host.id = 'cuttle-overlay-host';
	document.body.append(host);
	mount(App, { target: host.attachShadow({ mode: 'open' }) });
}
