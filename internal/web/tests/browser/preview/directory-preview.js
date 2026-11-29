/* Synthetic preview only. Production hosts supply their own bootstrap. */
window.directoryPreview = Directory.mount(document.getElementById('directory'), {
  snapshot: DIRECTORY_FIXTURE,
  involvementLabels: {'active':'Active','parked':'Parked','to-review':'To review','retired':'Retired','not-involved':'Not involved'},
  onPin: () => {},
  onRefresh: () => window.directoryPreview.update(DIRECTORY_FIXTURE,{state:'connected'}),
  onPair: () => window.directoryPreview.update(DIRECTORY_FIXTURE,{state:'connected'})
});
