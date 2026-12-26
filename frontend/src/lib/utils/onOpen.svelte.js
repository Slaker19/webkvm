import { untrack } from 'svelte';

// onOpen fills in the form of a dialog when it opens, and not again while it
// stays open. An effect that only looks at `open` also depends on the lists that
// init reads: it runs again each time that the page refreshes them, and what the
// user had chosen or typed is lost.
//
// key returns `open`, or something that also changes with the item shown.
export function onOpen(key, init) {
  let last;
  $effect(() => {
    const now = key();
    if (now && now !== last) untrack(init);
    last = now;
  });
}
