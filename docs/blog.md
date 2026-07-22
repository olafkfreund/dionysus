---
layout: default
title: Blog
description: Notes on building Dionysus - the design, the decisions, and the reasoning behind them.
permalink: /blog/
---

# Blog

Notes on building Dionysus: the design, the decisions, and the reasoning behind them.

<ul class="post-list">
{% for post in site.posts %}
  <li>
    <span class="date">{{ post.date | date: "%B %-d, %Y" }}</span>
    <a href="{{ post.url | relative_url }}">{{ post.title }}</a>
    {% if post.excerpt %}<p>{{ post.excerpt | strip_html | truncate: 180 }}</p>{% endif %}
  </li>
{% endfor %}
</ul>
