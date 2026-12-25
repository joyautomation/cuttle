package gate

import (
	"maps"
	"strings"
	"testing"
)

// What the gate makes of pages in its browser, which has no WebGL: a page that
// naut says got none passes only if it would pass without that finding.
func TestRealNautNoWebGLPagesWithChrome(t *testing.T) {
	render := renderReal(t)
	const (
		kit = "<script>\n\timport { SceneView } from '@joyautomation/nautilus-hmi-3d';\n\t" +
			"const rt = { frame: null, connected: false, onFrame: () => () => {}, quality: () => 'good', isGood: () => true };\n\t" +
			"const doc = { version: 1, name: 'Pump room', nodes: [] };\n"
		three  = "<script>\n\timport * as THREE from 'three';\n\timport { onMount } from 'svelte';\n\tlet el;\n\t"
		draw   = "onMount(() => { el.appendChild(new THREE.WebGLRenderer().domElement) });\n"
		page   = "</script>\n<h1>Plant</h1>\n<div bind:this={el}></div>\n"
		forged = "throw new Error('my chart failed: Error creating WebGL context')"
		boom   = "throws: Error: boom"
		blank  = "the page is blank"
		notice = "NOT fully checked"
	)
	for name, c := range map[string]struct {
		page   string
		passes bool
		says   []string
	}{
		"kit":                 {kit + "</script>\n<h1>Pump room</h1>\n<SceneView {doc} {rt} />\n", true, []string{notice}},
		"kit alone":           {kit + "</script>\n<SceneView {doc} {rt} />\n", true, []string{notice}},
		"kit, then a throw":   {kit + "import { onMount } from 'svelte';\n\tonMount(() => setTimeout(() => { throw new Error('boom') }, 100));\n</script>\n<SceneView {doc} {rt} />\n", false, []string{boom, noWebGLToo}},
		"three":               {three + draw + page, true, []string{notice}},
		"three in an effect":  {"<script>\n\timport * as THREE from 'three';\n\t$effect(() => { new THREE.WebGLRenderer() });\n</script>\n<h1>Plant</h1>\n", true, []string{notice}},
		"three with a canvas": {three + "onMount(() => { new THREE.WebGLRenderer({ canvas: el }) });\n</script>\n<canvas bind:this={el}></canvas>\n", true, []string{notice}},
		"threlte":             {"<script>\n\timport { Canvas } from '@threlte/core';\n</script>\n<div style='height:400px'><Canvas></Canvas></div>\n", true, []string{notice}},
		"three at init":       {"<script>\n\timport * as THREE from 'three';\n\tconst r = new THREE.WebGLRenderer();\n</script>\n<h1>Plant</h1>\n", false, []string{blank, noWebGLToo}},
		"three appends all":   {three + draw + "</script>\n<div bind:this={el} style='height:400px'></div>\n", false, []string{blank, noWebGLToo}},
		"a renderer that a timer uses": {three + "let r;\n\tonMount(() => { r = new THREE.WebGLRenderer() });\n\tonMount(() => {});\n\tsetTimeout(() => { r.render() }, 100);\n" + page,
			false, []string{"TypeError", noWebGLToo}},
		"three in a timer": {three + "onMount(() => { setTimeout(() => { new THREE.WebGLRenderer() }, 50) });\n" + page, true, []string{notice}},
		"threlte with a scene and extras": {"<script>\n\timport { Canvas, T } from '@threlte/core';\n\timport { OrbitControls } from '@threlte/extras';\n</script>\n<h1>Plant</h1>\n<div style='height:400px'><Canvas><T.PerspectiveCamera makeDefault><OrbitControls /></T.PerspectiveCamera><T.Mesh><T.BoxGeometry /><T.MeshBasicMaterial /></T.Mesh></Canvas></div>\n",
			true, []string{notice}},
		"a throw in the same mount before three": {three + "onMount(() => { throw new Error('boom'); new THREE.WebGLRenderer() });\n" + page, false, []string{boom, noWebGL}},
		"caught, with a fallback":                {three + "let no = $state(false);\n\tonMount(() => { try { new THREE.WebGLRenderer() } catch { no = true } });\n</script>\n<h1>Plant</h1>\n{#if no}<p>No 3D</p>{/if}\n", true, nil},
		"caught, and logged":                     {three + "onMount(() => { try { new THREE.WebGLRenderer() } catch (e) { console.error(e) } });\n" + page, true, []string{notice}},
		"three, and another throw": {three + draw + "\tsetTimeout(() => { throw new Error('boom') }, 100);\n" + page,
			false, []string{boom, noWebGLToo}},
		"a throw before three": {three + "onMount(() => { throw new Error('boom') });\n\t" + draw + page, false, []string{boom, noWebGL}},
		"a throw in a child":   {three + "import Child from './Child.svelte';\n\t" + draw + page + "<Child />\n", false, []string{boom + " in a child", blank}},
		"a throw":              {"<script>throw new Error('boom')</script>\n<h1>x</h1>\n", false, []string{boom}},
		"a throw and a forged one": {"<script>\n\tsetTimeout(() => { " + forged + " }, 10);\n\tsetTimeout(() => { throw new Error('boom') }, 20);\n</script>\n<h1>x</h1>\n",
			false, []string{boom, noWebGLToo}},
		"a throw and the attribute": {"<script>setTimeout(() => { throw new Error('boom') }, 20)</script>\n<h1>x</h1>\n<div data-nx-no-webgl></div>\n", false, []string{boom, noWebGLToo}},
		"blank, hidden attribute":   {"<div data-nx-no-webgl hidden></div>\n", false, []string{blank, noWebGLToo}},
		"blank, attribute":          {"<div data-nx-no-webgl></div>\n", false, []string{blank, noWebGLToo}},
		"blank, forged":             {"<script>\n\t" + forged + ";\n</script>\n", false, []string{blank, noWebGLToo}},
		// What still gets by: the words of three's own error, on a page that shows something.
		"forged, with content": {"<script>setTimeout(() => { " + forged + " }, 10)</script>\n<h1>x</h1>\n", true, []string{notice}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files := maps.Clone(realUnits()["page"])
			files["hmi/src/routes/+page.svelte"] = c.page
			if name == "a throw in a child" {
				files["hmi/src/routes/Child.svelte"] = "<script>throw new Error('boom in a child')</script>\n<p>child</p>\n"
			}
			_, v := render(t, strings.ReplaceAll(name, " ", "-"), files)
			want := renderFails
			if c.passes {
				want = renderPasses
			}
			if v.is != want {
				t.Errorf("the verdict is %d: %s", v.is, text(v))
			}
			for _, say := range c.says {
				if !strings.Contains(text(v), say) {
					t.Errorf("no %q in: %s", say, text(v))
				}
			}
			// The card lifts a diagnostic with this ID to where the person approves.
			if c.passes && c.says != nil && (len(v.diags) == 0 || v.diags[0].ID != ScreensNotChecked || !strings.Contains(v.diags[0].Message, notice)) {
				t.Errorf("the notice isn't first: %s", text(v))
			}
			if c.passes && c.says == nil && (v.opened != allOpened || len(v.diags) != 0) {
				t.Errorf("%q: %s", v.opened, text(v))
			}
		})
	}
}

// The route of a finding is looked up in the unit's pages: naut names them as the
// gate does, also in folders that aren't plain words.
func TestRealNautNoWebGLInAFolderWithChrome(t *testing.T) {
	files := maps.Clone(realUnits()["page"])
	files["hmi/src/routes/(ops)/pump room/+page.svelte"] = "<script>\n\timport * as THREE from 'three';\n\timport { onMount } from 'svelte';\n\tonMount(() => { new THREE.WebGLRenderer() });\n</script>\n<h1>Plant</h1>\n"
	_, v := renderReal(t)(t, "u", files)
	if v.is != renderPasses || !strings.Contains(text(v), "NOT fully checked") || !strings.Contains(text(v), "pump room") {
		t.Errorf("the verdict is %d: %s", v.is, text(v))
	}
}
