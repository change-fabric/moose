// Leaving the app for a provider, an approval page or sign-in is a full
// navigation. It lives in its own module so tests can replace it.
export function navigate(url: string): void {
  window.location.assign(url);
}
