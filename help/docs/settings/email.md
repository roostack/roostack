# Email

Roostack can send email in two ways, which you choose in **Settings →
Email**:

- **Through Roostack Cloud,** for a lab linked to [Roostack
  Cloud](cloud.md): there's nothing to set up.
- **Your own mail server:** your email provider's mail server (its *SMTP*
  server).

## Through Roostack Cloud

Roostack Cloud will send your lab's email only to the lab's own people,
and to each of them only once they've said yes. When you choose it,
Roostack will tell Roostack Cloud the address of everyone in the lab who
has one, and Roostack Cloud will email each address once to ask whether
they want your lab's email. Nothing more goes to an address until its
owner says yes, and every email after that has a link to stop them. The
question also lets someone say they never want to be asked again, by any
lab.

The emails come from Roostack Cloud's own address for labs, under your
lab's name, such as "Smith family (via Roostack Cloud)". They're plain
text with the same in HTML beside it, like Roostack's own, in a simpler
layout. Roostack Cloud won't send more than 250 emails a day for one
lab, and keeps 25 people per lab, those who get **Problems** first.

**Who gets what**, at the bottom of the page, says how each person stands:
confirmed, not confirmed yet, or turned down. Someone who hasn't confirmed
gets nothing, and Roostack won't try their notifications again and again.
A test email to someone who hasn't confirmed will say so.

Each person can turn the lab's email through Roostack Cloud off and on
again themselves, on the **Notifications** tab of [Your
account](people.md#your-account). Turned off, it stops at once. Turned
on, it starts again at once if they've confirmed before; if they never
have, Roostack Cloud will email them its question first. Someone who
asked never to be asked again, by any lab, can only undo that by writing
to Roostack Cloud.

Your mail server's settings are kept when you choose Roostack Cloud, so
you can go back to them. Roostack Cloud sends only to the lab's own
people; if your lab needs to email anyone else, use your own mail server.

## Your own mail server

Your provider's help pages list its SMTP details, usually under "set up
mail in another app" or "SMTP". You need:

SMTP server
:   Such as `smtp.fastmail.com` or `smtp.gmail.com`.

Connection
:   **STARTTLS** on port **587** for most providers, or **TLS** on port
    **465**. Either way the connection is encrypted: Roostack never sends
    your password over a connection that isn't.

Username and password
:   Usually your email address, and an **app password**: a separate
    password your provider makes for one app, which you can cancel without
    changing your main one. The password will be kept on the server,
    readable only by Roostack, and never shown again.

Send from
:   The address emails come from. Many providers only allow addresses you
    own, such as one on your domain.

Choose **Save**, then **Send a test email** to check it works. If it
doesn't arrive, look in your spam folder; if Roostack shows an error, it
will say which step failed (reaching the server, the password, or the
sender address).

## Going without email { #without }

Until email is set up, Home will say so to Owners under **Needs
attention** once the first backup has finished, since nobody will hear
about a failed backup unless they look. If you don't want email, choose
**Don't use email** in **Settings → Email** and it will stop asking. You
can still set email up there later.

## Services' email

Some services send email of their own, such as Forgejo's notifications
or a password reset in Paperless-ngx. Roostack will give each one a username
and password on a small mail server it runs for the lab's services, and send their
email the way you chose here. Until you set email up, those services have
no email settings and behave as they do without email; once you save,
Roostack will restart them with the settings.

Through Roostack Cloud, a service's email goes only to the lab's people
who have confirmed, even when the service tries to email someone else:
that email won't be sent, and the service's page will say so. Through
your own mail server, it can go to anyone, from your **Send from**
address under the service's name. Each service's page lists its last ten
emails, sent or refused.

## Who gets email

Each person adds their own address on the **Account** tab of
[Your account](people.md#your-account). Leave it empty to get
no email, except as an Owner: every Owner has an address so that the lab
can reach them. Someone made an Owner without one will be asked for it
before anything else.

## Notifications

On the **Notifications** tab of [Your account](people.md#your-account),
choose what Roostack emails you about:

Problems
:   Backups failing, a disk running low, a service or server that stopped
    working, or updates that failed. Roostack will email you once a problem
    has lasted ten minutes (a blip that fixes itself sends nothing), then
    once a day while it lasts, and once more when it's fixed.

Waiting for you
:   Something Roostack can't finish without you, such as a restart to
    finish installing updates, once it has waited a day.

Security for the lab (Owners)
:   A new Owner or Admin, someone's password or two-factor reset, a server
    joining the lab, or another lab starting to store backups here.

Weekly summary
:   On Monday mornings: each server's backups and disk space, the attacks
    CrowdSec saw and blocked on your public addresses, and anything still
    needing attention.

Owners see who gets what at the bottom of **Settings → Email**. On a lab
linked to [Roostack Cloud](cloud.md), it also says whether each person
getting Problems has confirmed Roostack Cloud's emails about the lab.

Owners and Admins get the first three unless they change it; Members can't
act on the lab's problems, so they get none of them. Everyone always gets
security emails about their own account: a password or two-factor change,
a reset, a sign-in from a new browser, or codes locked after wrong tries. If
one of those wasn't you, change your password and tell your lab's Owner.
