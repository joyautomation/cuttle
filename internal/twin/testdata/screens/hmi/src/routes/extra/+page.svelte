<script lang="ts">
  const name = String(1);
  const load = () => import(name);
</script>

<button onclick={load}>Extra</button>
