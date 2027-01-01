// Set by the Go server when serving the SPA. This only controls presentation.
export const zimaOS =
  typeof document !== 'undefined' && document.documentElement.dataset.zimaos === '1';
