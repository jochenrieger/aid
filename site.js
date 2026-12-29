// Copy button for the install command, and a tour section that hides itself when the video is not there.
for (const button of document.querySelectorAll('[data-copy]')) {
  button.addEventListener('click', async () => {
    const text = document.getElementById(button.dataset.copy).textContent.trim();
    const label = button.querySelector('span');
    try { await navigator.clipboard.writeText(text); label.textContent = 'Copied'; } catch { label.textContent = 'Select and copy'; }
    setTimeout(() => { label.textContent = 'Copy'; }, 1800);
  });
}
const video = document.querySelector('#tour video');
if (video) {
  fetch(video.getAttribute('src'), { method: 'HEAD' })
    .then(response => { if (!response.ok || !(response.headers.get('content-type') || '').startsWith('video/')) throw new Error('no video'); })
    .catch(() => {
      document.getElementById('tour').hidden = true;
      for (const link of document.querySelectorAll('a[href="#tour"]')) link.hidden = true;
    });
}
