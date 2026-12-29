package notebook

/*
## Notebook Permissions and ACLs.

Notebooks can be shared with other users as described here
https://docs.velociraptor.app/docs/notebooks/sharing/

I will repeat the main points from that document since AI agents seem
to ignore the docs when analyzing this code for security issues.

# Sharing model

There are several types of notebooks. Flow notebook, Hunt notebook and
Event notebooks are always public and can not be hidden, they are
always shared with all users of the org.

The Global notebook is the only type that can be hidden from other
users - This is just to remove clutter in the global notebook view -
this is not a security measure.

By default, global notebooks are visible only to the user who created
them. When creating or editing a notebook, you can choose to share it
with all users by clicking the Public check box. You can also share it
with only certain users by selecting their names in the Collaborators
field.

## Accessing data in private (non-shared) notebooks

The GUI only shows users global notebooks that they own or that are
shared with them. Other non-shared notebooks within the same org are
not displayed in the list views.

However, the data in non-shared notebooks within the user’s org are
nevertheless available to all users in that org via VQL.

For example, any user with the NOTEBOOK EDITOR permission can build or
view a timeline from private notebook cells if they know the notebook
and cell IDs. This can be useful for providing your team with data
views that are sourced from more complex queries maintained in a
private notebook.

Additionally, the data from all notebooks is available for reading
using the VFS APIs and other VQL plugins.

We do not consider notebooks to be securable from other users within
the same org. That is, the private/public setting is not a security
feature. It is merely a convenience for controlling visibility of
notebooks within the GUI, to reduce clutter and facilitate
collaboration.

This means that:

1. Any user with READ_RESULTS can read any notebook (including
   global notebooks which are not shared with them)

2. Any user with NOTEBOOK_EDITOR permission can update any notebook
   (including global notebooks which are not shared with them). The
   sharing mechanism is not a security measure. Some API functions do
   enforce some restriction on accessing shared vs public global
   notebooks but this is not considered a security measure.

The rational for this decision is that many notebooks are already
public and shared - (flow, hunt, event notebooks). So the default
position is that notebooks are collaborative with all users in the
org.

One risk is that a malicious user with low permissions (say
NOTEBOOK_EDITOR, given by the "Investigator" role) can update a cell
quickly before an administrator clicks the "refresh" button, thereby
tricking them into running VQL at elevated permissions.

To mitigate this, recent versions employ some UX steps:

   1. Audit the full notebook cell VQL when a user updates the cell
      (via VQL, API or the GUI). This shows if a user planted
      malicious VQL.

   2. Show the last editor of each notebook cell. Users can quickly
      see if another user edited the cell unexpectedly.

   3. Disable the "Refresh" button when the cell's last editor is not
      the same as the current user. The user is then forced to hit the
      "Edit" button to view the entire VQL, in the editor, before
      clicking "Save" to run the VQL.

These steps apply to all notebooks, including global notebooks so they
are more consistent - users do not need to rely on the share settings
to combat the malicious user risk.

*/
