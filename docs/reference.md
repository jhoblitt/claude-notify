# claude-notify reference

The exact rules behind the [README](../README.md): every setting, every
rule for who can wake a session and who is named, and what `status`,
`monitor` and `doctor` print. [demo.md](demo.md) walks through one session
and one pull request, from binding the thread to waking the session.

- [Install details](#install-details)
- [The daemon](#the-daemon)
  - [The log](reference/daemon.md#the-log)
- [Delivery and receipts](#delivery-and-receipts)
- [Configuration](#configuration)
  - [Moving from the top-level keys](reference/configuration.md#moving-from-the-top-level-keys)
- [Binding threads](#binding-threads)
- [GitLab](#gitlab)
- [GitHub security advisories](#github-security-advisories)
- [status](#status)
- [monitor](#monitor)
- [doctor](#doctor)
- [Who can wake a session](#who-can-wake-a-session)
- [What wakes and what is held](#what-wakes-and-what-is-held)
- [Who is named in a digest](#who-is-named-in-a-digest)
- [Not yet](#not-yet)

## Install details

Moved to [Install details](reference/install.md#install-details).

- [The plugin's old name](reference/install.md#the-plugins-old-name)
- [The standing note](reference/install.md#the-standing-note)

## The daemon

Moved to [The daemon](reference/daemon.md#the-daemon).

- [What a sweep reads](reference/daemon.md#what-a-sweep-reads)
- [The log](reference/daemon.md#the-log)
- [The state files](reference/daemon.md#the-state-files)

## Delivery and receipts

Moved to [Delivery and receipts](reference/daemon.md#delivery-and-receipts).

## Configuration

Moved to [Configuration](reference/configuration.md#configuration).

- [Other keys](reference/configuration.md#other-keys)
- [github.com's wake list](reference/configuration.md#githubcoms-wake-list)
- [hosts](reference/configuration.md#hosts)
- [Moving from the top-level keys](reference/configuration.md#moving-from-the-top-level-keys)

## Binding threads

Moved to [Binding threads](reference/binding.md#binding-threads).

- [Registering what a session follows](reference/binding.md#registering-what-a-session-follows)
- [Automatic binding](reference/binding.md#automatic-binding)

## GitLab

Moved to [GitLab](reference/gitlab.md#gitlab).

- [Naming a merge request](reference/gitlab.md#naming-a-merge-request)
- [Naming an issue](reference/gitlab.md#naming-an-issue)
- [The token](reference/gitlab.md#the-token)
- [What is read](reference/gitlab.md#what-is-read)
- [CI](reference/gitlab.md#ci)
- [Who can wake a session on GitLab](reference/gitlab.md#who-can-wake-a-session-on-gitlab)
- [Who is named on GitLab](reference/gitlab.md#who-is-named-on-gitlab)
- [Pace](reference/gitlab.md#pace)

## GitHub security advisories

Moved to [GitHub security advisories](reference/advisories.md#github-security-advisories).

- [Naming an advisory](reference/advisories.md#naming-an-advisory)
- [What is read](reference/advisories.md#what-is-read)
- [What a session is told](reference/advisories.md#what-a-session-is-told)
- [Who can wake a session on an advisory](reference/advisories.md#who-can-wake-a-session-on-an-advisory)
- [Binding from the private fork](reference/advisories.md#binding-from-the-private-fork)
- [The token](reference/advisories.md#the-token)

## status

Moved to [status](reference/commands.md#status).

- [Session names](reference/commands.md#session-names)
- [Previewing what waits](reference/commands.md#previewing-what-waits)
- [One session](reference/commands.md#one-session)

## monitor

Moved to [monitor](reference/commands.md#monitor).

## doctor

Moved to [doctor](reference/commands.md#doctor).

## Who can wake a session

Moved to [Who can wake a session](reference/waking.md#who-can-wake-a-session).

## What wakes and what is held

Moved to [What wakes and what is held](reference/waking.md#what-wakes-and-what-is-held).

- [How comments are told](reference/waking.md#how-comments-are-told)
- [Budgets](reference/waking.md#budgets)

## Who is named in a digest

Moved to [Who is named in a digest](reference/waking.md#who-is-named-in-a-digest).

## Not yet

Moved to [Not yet](reference/not-yet.md#not-yet).
